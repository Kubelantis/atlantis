// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/federation"
	"github.com/runatlantis/atlantis/server/events/vcs/github"
)

// newFederationScope returns this server's scope in federation mode, or nil
// when the server isn't an instance. It checks everything that doesn't need
// GitHub.
func newFederationScope(userConfig UserConfig, globalCfg valid.GlobalCfg) (*federation.Scope, error) {
	if globalCfg.Instance == "" {
		if userConfig.InstanceConfig != "" {
			return nil, errors.New("--instance-config needs instance in the server-side repo config: without it, this server would act on every directory")
		}
		return nil, nil
	}
	if userConfig.InstanceConfig == "" {
		return nil, fmt.Errorf("instance %q is set in the server-side repo config, but --instance-config isn't", globalCfg.Instance)
	}
	installation, err := federation.Load(userConfig.InstanceConfig)
	if err != nil {
		return nil, err
	}
	scope, err := federation.NewScope(installation, globalCfg.Instance)
	if err != nil {
		return nil, err
	}

	if userConfig.GitlabUser != "" || userConfig.BitbucketUser != "" || userConfig.AzureDevopsUser != "" || userConfig.GiteaUser != "" {
		return nil, errors.New("federation mode supports GitHub only: remove the credentials for other VCS hosts")
	}
	if user := scope.Instance.User; user != "" {
		if userConfig.GithubAppID != 0 || !scope.Instance.HasLogin(userConfig.GithubUser) {
			return nil, fmt.Errorf("instance %q has a user in the installation map: set --gh-user=%s and its token, and remove --gh-app-id. For a GitHub App, set bot instead of user in the map", scope.Instance.Name, user)
		}
	} else if !federationSetupOnly(scope, userConfig) && (userConfig.GithubUser != "" || userConfig.GithubAppID == 0) {
		return nil, fmt.Errorf("instance %q has a bot in the installation map, so it needs a GitHub App: set --gh-app-id and its key, and remove --gh-user. For a token, set user instead of bot in the map. To create the app, set only --gh-user=%s and a placeholder --gh-token, and open /github-app/setup", scope.Instance.Name, scope.Instance.Bot)
	}
	if userConfig.APISecret != "" || userConfig.EnableDriftDetection {
		return nil, errors.New("federation mode doesn't support the API yet: remove --api-secret and --enable-drift-detection")
	}
	if userConfig.Automerge || userConfig.AutomergeMethod != "" || userConfig.DisableAutomergeLabel != "" {
		return nil, errors.New("in federation mode automerge is set in the installation map, the same for every instance: remove --automerge, --automerge-method and --disable-automerge-label")
	}
	if userConfig.SilenceVCSStatusNoPlans || userConfig.SilenceVCSStatusNoProjects {
		return nil, errors.New("federation mode needs every commit status, because instances read each other's before merging: remove --silence-vcs-status-no-plans and --silence-vcs-status-no-projects")
	}
	// Both have the same default, which can't be told apart from a setting.
	const defaultName = "atlantis"
	if name := userConfig.VCSStatusName; name != "" && name != defaultName && name != scope.Instance.StatusName {
		return nil, fmt.Errorf("--vcs-status-name is %q, but the installation map gives instance %q the name %q: remove the flag", name, scope.Instance.Name, scope.Instance.StatusName)
	}
	if name := userConfig.ExecutableName; name != "" && name != defaultName && name != scope.Instance.Command {
		return nil, fmt.Errorf("--executable-name is %q, but the installation map gives instance %q the command %q: remove the flag", name, scope.Instance.Name, scope.Instance.Command)
	}
	for name := range strings.SplitSeq(userConfig.IgnoreVCSStatusNames, ",") {
		for _, instance := range installation.Instances() {
			if strings.EqualFold(strings.TrimSpace(name), instance.StatusName) {
				return nil, fmt.Errorf("--ignore-vcs-status-names has %q, the status name of instance %q: it would hide that instance's failed plans", name, instance.Name)
			}
		}
	}
	for _, instance := range installation.Instances() {
		if instance.Address != "" {
			return nil, fmt.Errorf("instance %q has an address, but forwarding events isn't supported yet", instance.Name)
		}
	}
	return scope, nil
}

// withFederationSettings returns userConfig with the settings that the
// installation map decides.
func withFederationSettings(userConfig UserConfig, scope *federation.Scope) UserConfig {
	userConfig.VCSStatusName = scope.Instance.StatusName
	userConfig.ExecutableName = scope.Instance.Command
	userConfig.Automerge = scope.Map.Automerge.Enabled
	userConfig.AutomergeMethod = scope.Map.Automerge.Method
	userConfig.DisableAutomergeLabel = scope.Map.Automerge.DisableLabel
	return userConfig
}

// withInstanceStorePrefixes returns globalCfg with a prefix of the instance's
// own for each external store that has none, so that instances can share a
// bucket. The Helm chart has the same defaults.
func withInstanceStorePrefixes(globalCfg valid.GlobalCfg, scope *federation.Scope) valid.GlobalCfg {
	for prefix, kind := range map[*string]string{
		&globalCfg.ExternalStores.PlanStore.S3.Prefix: "plans",
		&globalCfg.ExternalStores.LogStore.S3.Prefix:  "job-logs",
	} {
		if strings.Trim(*prefix, "/") == "" {
			*prefix = "atlantis/" + scope.Instance.Name + "/" + kind
		}
	}
	return globalCfg
}

// federationSetupOnly reports whether a new instance runs only to create its
// GitHub App: it has no app, and its bot as a placeholder user. It must not
// act on events, even if the token turns out to be real.
func federationSetupOnly(scope *federation.Scope, userConfig UserConfig) bool {
	return scope != nil && scope.Instance.Bot != "" && userConfig.GithubAppID == 0 && userConfig.GithubUser != "" &&
		federation.NormalizeBot(userConfig.GithubUser) == scope.Instance.Bot
}

// checkFederationIdentity asks GitHub which app or user this server's
// credentials belong to, and returns an error unless it's the bot or user of
// the server's instance. For an app, it then sets the slug in the credentials,
// which is optional configuration.
func checkFederationIdentity(scope *federation.Scope, credentials github.Credentials, hostname string) error {
	if scope.Instance.User != "" {
		user, ok := credentials.(*github.UserCredentials)
		if !ok {
			return errors.New("the instance has a user in the installation map, so it needs a GitHub token")
		}
		login, err := user.LoginFromToken(context.Background(), hostname)
		if err != nil {
			return fmt.Errorf("checking the GitHub token of instance %q: %w", scope.Instance.Name, err)
		}
		return scope.CheckUser(login)
	}
	app, ok := credentials.(*github.AppCredentials)
	if !ok {
		return errors.New("the instance has a bot in the installation map, so it needs a GitHub App")
	}
	slug, err := app.SlugFromKey(context.Background())
	if err != nil {
		return fmt.Errorf("checking the GitHub App of instance %q: %w", scope.Instance.Name, err)
	}
	if err := scope.CheckApp(slug); err != nil {
		return err
	}
	if app.AppSlug != "" && federation.NormalizeBot(app.AppSlug) != scope.Instance.Bot {
		return fmt.Errorf("--gh-app-slug is %q, but the bot of instance %q is %q", app.AppSlug, scope.Instance.Name, scope.Instance.Bot)
	}
	app.AppSlug = slug
	return nil
}
