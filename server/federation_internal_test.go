// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"crypto/tls"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mitchellh/go-homedir"
	"github.com/uber-go/tally/v4/prometheus"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/federation"
	"github.com/runatlantis/atlantis/server/core/kube/kubedb/kubedbtest"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/vcs/github"
	"github.com/runatlantis/atlantis/server/events/vcs/github/testdata"
	. "github.com/runatlantis/atlantis/testing"
)

const testInstallationMap = `
default_instance: main
instances:
  main: { bot: octoapp }
  gcp:  { owned_dirs: ['^gcp/'], bot: atlantis-gcp }
  aws:  { owned_dirs: ['^aws/'], user: Octouser }
`

func writeInstallationMap(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "installation.yaml")
	Ok(t, os.WriteFile(file, []byte(content), 0o600))
	return file
}

func TestNewFederationScope(t *testing.T) {
	scope, err := newFederationScope(UserConfig{GithubUser: "user", GitlabUser: "user"}, valid.GlobalCfg{})
	Ok(t, err)
	Assert(t, scope == nil, "a server without instance isn't in federation mode")

	scope, err = newFederationScope(UserConfig{
		InstanceConfig:       writeInstallationMap(t, testInstallationMap),
		GithubAppID:          1,
		IgnoreVCSStatusNames: "other,",
		VCSStatusName:        "atlantis",
		ExecutableName:       "atlantis-gcp",
	}, valid.GlobalCfg{Instance: "gcp"})
	Ok(t, err)
	Equals(t, "gcp", scope.Instance.Name)
	Assert(t, scope.Owns("gcp/network"), "gcp owns its directories")
	Assert(t, !federationSetupOnly(scope, UserConfig{GithubAppID: 1}), "an instance with an app is ready")

	for _, user := range []string{"atlantis-gcp", "atlantis-gcp[bot]"} {
		setup := UserConfig{InstanceConfig: writeInstallationMap(t, testInstallationMap), GithubUser: user}
		scope, err = newFederationScope(setup, valid.GlobalCfg{Instance: "gcp"})
		Ok(t, err)
		Assert(t, federationSetupOnly(scope, setup), "the bot as a placeholder user lets the app be created")
	}
}

func TestNewFederationScope_Invalid(t *testing.T) {
	file := writeInstallationMap(t, testInstallationMap)
	private := writeInstallationMap(t, strings.Replace(testInstallationMap, "bot: atlantis-gcp", "bot: atlantis-gcp, address: 'https://gcp.internal'", 1))
	cases := map[string]struct {
		userConfig UserConfig
		instance   string
		err        string
	}{
		"map without instance":   {UserConfig{InstanceConfig: file, GithubAppID: 1}, "", "needs instance"},
		"instance without map":   {UserConfig{GithubAppID: 1}, "gcp", "--instance-config isn't"},
		"missing map":            {UserConfig{InstanceConfig: file + "x", GithubAppID: 1}, "gcp", "reading installation map"},
		"unknown instance":       {UserConfig{InstanceConfig: file, GithubAppID: 1}, "azure", "not in the installation map"},
		"other VCS":              {UserConfig{InstanceConfig: file, GithubAppID: 1, GitlabUser: "u"}, "gcp", "GitHub only"},
		"GitHub token":           {UserConfig{InstanceConfig: file, GithubUser: "someone"}, "gcp", "needs a GitHub App"},
		"another instance's bot": {UserConfig{InstanceConfig: file, GithubUser: "octoapp"}, "gcp", "needs a GitHub App"},
		"user without a token":   {UserConfig{InstanceConfig: file}, "aws", "set --gh-user=octouser"},
		"another user":           {UserConfig{InstanceConfig: file, GithubUser: "someone"}, "aws", "set --gh-user=octouser"},
		"app instead of user":    {UserConfig{InstanceConfig: file, GithubAppID: 1}, "aws", "remove --gh-app-id"},
		"no credentials":         {UserConfig{InstanceConfig: file}, "gcp", "needs a GitHub App"},
		"app and token":          {UserConfig{InstanceConfig: file, GithubUser: "atlantis-gcp", GithubAppID: 1}, "gcp", "needs a GitHub App"},
		"API":                    {UserConfig{InstanceConfig: file, GithubAppID: 1, APISecret: "s"}, "gcp", "doesn't support the API"},
		"drift detection":        {UserConfig{InstanceConfig: file, GithubAppID: 1, EnableDriftDetection: true}, "gcp", "doesn't support the API"},
		"automerge flag":         {UserConfig{InstanceConfig: file, GithubAppID: 1, Automerge: true}, "gcp", "automerge is set in the installation map"},
		"automerge method flag":  {UserConfig{InstanceConfig: file, GithubAppID: 1, AutomergeMethod: "squash"}, "gcp", "automerge is set in the installation map"},
		"automerge label flag":   {UserConfig{InstanceConfig: file, GithubAppID: 1, DisableAutomergeLabel: "hold"}, "gcp", "automerge is set in the installation map"},
		"silenced no plans":      {UserConfig{InstanceConfig: file, GithubAppID: 1, SilenceVCSStatusNoPlans: true}, "gcp", "needs every commit status"},
		"silenced no projects":   {UserConfig{InstanceConfig: file, GithubAppID: 1, SilenceVCSStatusNoProjects: true}, "gcp", "needs every commit status"},
		"other status name":      {UserConfig{InstanceConfig: file, GithubAppID: 1, VCSStatusName: "tf"}, "gcp", "--vcs-status-name"},
		"other command":          {UserConfig{InstanceConfig: file, GithubAppID: 1, ExecutableName: "tf"}, "gcp", "--executable-name"},
		"ignored instance":       {UserConfig{InstanceConfig: file, GithubAppID: 1, IgnoreVCSStatusNames: "x, atlantis-main"}, "gcp", `status name of instance "main"`},
		"private instance":       {UserConfig{InstanceConfig: private, GithubAppID: 1}, "main", "isn't supported yet"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := newFederationScope(c.userConfig, valid.GlobalCfg{Instance: c.instance})
			Assert(t, err != nil && strings.Contains(err.Error(), c.err), "expected %q, got %v", c.err, err)
		})
	}
}

// Every instance gets the same automerge settings.
func TestWithFederationSettings(t *testing.T) {
	installation, err := federation.Parse([]byte("automerge: { enabled: true, method: squash, disable_label: hold }\n" + testInstallationMap))
	Ok(t, err)
	for _, name := range []string{"main", "gcp", "aws"} {
		scope, err := federation.NewScope(installation, name)
		Ok(t, err)
		Equals(t, UserConfig{
			DataDir: "/data", VCSStatusName: "atlantis-" + name, ExecutableName: "atlantis-" + name,
			Automerge: true, AutomergeMethod: "squash", DisableAutomergeLabel: "hold",
		}, withFederationSettings(UserConfig{DataDir: "/data", ExecutableName: "atlantis"}, scope))
	}
}

// Instances that share a bucket don't share plans or logs, unless they're told to.
func TestWithInstanceStorePrefixes(t *testing.T) {
	installation, err := federation.Parse([]byte(testInstallationMap))
	Ok(t, err)
	scope, err := federation.NewScope(installation, "gcp")
	Ok(t, err)
	for _, c := range []struct{ plans, logs, expPlans, expLogs string }{
		{"", "", "atlantis/gcp/plans", "atlantis/gcp/job-logs"},
		{"/", "", "atlantis/gcp/plans", "atlantis/gcp/job-logs"},
		{"custom/plans", "", "custom/plans", "atlantis/gcp/job-logs"},
	} {
		before := valid.GlobalCfg{ExternalStores: valid.ExternalStores{
			PlanStore: valid.PlanStoreConfig{Type: "s3", S3: valid.S3StoreConfig{Bucket: "b", Prefix: c.plans}},
			LogStore:  valid.LogStoreConfig{Type: "s3", S3: valid.S3StoreConfig{Bucket: "b", Prefix: c.logs}},
		}}
		after := withInstanceStorePrefixes(before, scope)
		Equals(t, c.expPlans, after.ExternalStores.PlanStore.S3.Prefix)
		Equals(t, c.expLogs, after.ExternalStores.LogStore.S3.Prefix)
		Equals(t, "b", after.ExternalStores.PlanStore.S3.Bucket)
		Equals(t, c.plans, before.ExternalStores.PlanStore.S3.Prefix)
	}
}

func TestCheckFederationIdentity(t *testing.T) {
	transport := http.DefaultTransport.(*http.Transport)
	orig := transport.TLSClientConfig
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // nolint: gosec
	defer func() { transport.TLSClientConfig = orig }()
	host, err := testdata.GithubAppTestServer(t)
	Ok(t, err)

	installation, err := federation.Parse([]byte(testInstallationMap))
	Ok(t, err)
	credentials := func(slug string) *github.AppCredentials {
		return &github.AppCredentials{AppID: 1, Key: []byte(testdata.PrivateKey), Hostname: host, AppSlug: slug}
	}

	// The key of the test server belongs to octoapp, the bot of main.
	main, err := federation.NewScope(installation, "main")
	Ok(t, err)
	app := credentials("")
	Ok(t, checkFederationIdentity(main, app, host))
	Equals(t, "octoapp", app.AppSlug)
	Ok(t, checkFederationIdentity(main, credentials("octoapp"), host))
	ErrContains(t, "--gh-app-slug", checkFederationIdentity(main, credentials("atlantis-gcp"), host))

	gcp, err := federation.NewScope(installation, "gcp")
	Ok(t, err)
	ErrContains(t, `belongs to "octoapp"`, checkFederationIdentity(gcp, credentials(""), host))
	ErrContains(t, `belongs to "octoapp"`, checkFederationIdentity(gcp, credentials("atlantis-gcp"), host))
	ErrContains(t, "needs a GitHub App", checkFederationIdentity(main, &github.UserCredentials{User: "octoapp"}, host))

	aws, err := federation.NewScope(installation, "aws")
	Ok(t, err)
	Ok(t, checkFederationIdentity(aws, &github.UserCredentials{User: "octouser", Token: testdata.UserToken}, host))
	other, err := federation.Parse([]byte(strings.Replace(testInstallationMap, "Octouser", "someone", 1)))
	Ok(t, err)
	someone, err := federation.NewScope(other, "aws")
	Ok(t, err)
	ErrContains(t, `belongs to "Octouser"`, checkFederationIdentity(someone, &github.UserCredentials{User: "someone", Token: testdata.UserToken}, host))
	ErrContains(t, "checking the GitHub token", checkFederationIdentity(aws, &github.UserCredentials{User: "octouser", Token: "wrong"}, host))
	ErrContains(t, "needs a GitHub token", checkFederationIdentity(aws, credentials("octouser"), host))
}

func TestNewServer_Federation(t *testing.T) {
	// The server writes the app's git credentials to the home directory.
	t.Setenv("HOME", t.TempDir())
	homedir.DisableCache = true
	defer func() { homedir.DisableCache = false }()

	transport := http.DefaultTransport.(*http.Transport)
	orig := transport.TLSClientConfig
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // nolint: gosec
	defer func() { transport.TLSClientConfig = orig }()
	host, err := testdata.GithubAppTestServer(t)
	Ok(t, err)

	metricsConfig := ""
	newServer := func(instance string, credentials UserConfig) (*Server, error) {
		repoConfig := filepath.Join(t.TempDir(), "repos.yaml")
		Ok(t, os.WriteFile(repoConfig, []byte("instance: "+instance+"\n"+metricsConfig), 0o600))
		return NewServer(UserConfig{
			DataDir:             t.TempDir(),
			AtlantisURL:         "http://example.com",
			KubernetesNamespace: "atlantis",
			KubernetesIdentity:  "atlantis-0",
			ClusterAddress:      "http://127.0.0.1:4142",
			GithubHostname:      host,
			GithubAppID:         credentials.GithubAppID,
			GithubAppKey:        credentials.GithubAppKey,
			GithubUser:          credentials.GithubUser,
			GithubToken:         credentials.GithubToken,
			WriteGitCreds:       true,
			AllowCommands:       "plan",
			RepoConfig:          repoConfig,
			StatsNamespace:      "atlantis",
			InstanceConfig:      writeInstallationMap(t, "shared_command: atlantis\n"+testInstallationMap),
		}, Config{
			KubeClient:      kubedbtest.FakeClient(t),
			AtlantisVersion: "test",
		})
	}

	app := UserConfig{GithubAppID: 1, GithubAppKey: testdata.PrivateKey}
	metricsConfig = "metrics: { prometheus: { endpoint: /metrics } }\n"
	s, err := newServer("main", app)
	Ok(t, err)
	metricsConfig = ""
	installation, err := federation.Parse([]byte("shared_command: atlantis\n" + testInstallationMap))
	Ok(t, err)
	for name, handler := range map[string]http.HandlerFunc{"healthz": s.Healthz, "status": s.StatusController.Get} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodGet, "/", nil))
		Assert(t, strings.Contains(w.Body.String(), `"sha256": "`+installation.Hash()+`"`), "%s must have the hash of the map: %s", name, w.Body)
	}
	Ok(t, s.StatsCloser.Close()) // Flushes.
	metricsResponse := httptest.NewRecorder()
	s.StatsReporter.(prometheus.Reporter).HTTPHandler().ServeHTTP(metricsResponse, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	Assert(t, strings.Contains(metricsResponse.Body.String(), `atlantis_federation_installation_map_info{federation_instance="main",sha256="`+installation.Hash()+`"} 1`), "the metrics must have the hash of the map")
	controller := s.VCSEventsController
	Assert(t, controller.Federation != nil && controller.Federation.Map.IsInstanceLogin("atlantis-gcp[bot]"), "commands from other instances' apps must be ignored")
	Assert(t, controller.CommentParser.Parse("atlantis plan", models.Github).Command.IsShared(), "the shared command must be answered")
	Assert(t, !controller.CommentParser.Parse("@octoapp plan", models.Github).Ignore, "mentions of the instance's app must be answered")
	Assert(t, controller.CommentParser.Parse("@ plan", models.Github).Ignore, "an empty mention must be ignored")

	_, err = newServer("gcp", app)
	ErrContains(t, `belongs to "octoapp"`, err)

	// Until its app exists, an instance only offers the page to create it.
	s, err = newServer("gcp", UserConfig{GithubUser: "atlantis-gcp", GithubToken: "placeholder"})
	Ok(t, err)
	w := httptest.NewRecorder()
	s.GithubAppController.New(w, httptest.NewRequest(http.MethodGet, "/github-app/setup", nil))
	Equals(t, http.StatusOK, w.Code)
	Assert(t, strings.Contains(html.UnescapeString(w.Body.String()), `"name": "atlantis-gcp"`), "the app must get the name of the bot: %s", w.Body)
	event := httptest.NewRequest(http.MethodPost, "/events", strings.NewReader("{}"))
	event.Header.Set("X-Github-Event", "issue_comment")
	w = httptest.NewRecorder()
	s.VCSEventsController.Post(w, event)
	Equals(t, http.StatusBadRequest, w.Code)
	Assert(t, strings.Contains(w.Body.String(), "not configured to support GitHub"), "events must be ignored: %s", w.Body)

	// With a token, the instance is ready at once.
	s, err = newServer("aws", UserConfig{GithubUser: "octouser", GithubToken: testdata.UserToken})
	Ok(t, err)
	Assert(t, !s.VCSEventsController.CommentParser.Parse("@octouser plan", models.Github).Ignore, "mentions of the instance's user must be answered")
	Equals(t, []models.VCSHostType{models.Github}, s.VCSEventsController.SupportedVCSHosts)
	_, err = newServer("aws", UserConfig{GithubUser: "octouser", GithubToken: "wrong"})
	ErrContains(t, "checking the GitHub token", err)
}
