// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"fmt"
	"strings"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/instance"
)

// ConfigureInstance resolves the instance selected by server-side repo config,
// validates explicit VCS bot identities, and applies the derived command and
// status names before controllers are constructed.
func ConfigureInstance(userConfig *UserConfig, globalCfg valid.GlobalCfg) (*instance.Scope, error) {
	if strings.TrimSpace(globalCfg.Instance) == "" {
		return nil, nil
	}
	if strings.TrimSpace(userConfig.InstanceConfig) == "" {
		return nil, fmt.Errorf("server-side instance %q requires --instance-config", globalCfg.Instance)
	}

	installation, err := instance.Load(userConfig.InstanceConfig)
	if err != nil {
		return nil, err
	}
	scope, err := installation.Select(globalCfg.Instance)
	if err != nil {
		return nil, err
	}

	configuredBots := []struct {
		provider string
		value    string
	}{
		{provider: "GitHub", value: userConfig.GithubUser},
		{provider: "GitLab", value: userConfig.GitlabUser},
		{provider: "Gitea", value: userConfig.GiteaUser},
		{provider: "Bitbucket", value: userConfig.BitbucketUser},
		{provider: "Azure DevOps", value: userConfig.AzureDevopsUser},
	}
	for _, configured := range configuredBots {
		if configured.value == "" {
			continue
		}
		actual := strings.TrimPrefix(configured.value, "@")
		expected := strings.TrimPrefix(scope.Bot, "@")
		if !strings.EqualFold(actual, expected) {
			return nil, fmt.Errorf("%s bot user %q does not match instance %q bot %q", configured.provider, configured.value, scope.Name, scope.Bot)
		}
	}

	userConfig.ExecutableName = scope.ExecutableName
	userConfig.VCSStatusName = scope.StatusName
	return scope, nil
}
