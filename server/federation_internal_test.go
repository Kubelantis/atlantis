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
		"unknown instance":       {UserConfig{InstanceConfig: file, GithubAppID: 1}, "aws", "not in the installation map"},
		"other VCS":              {UserConfig{InstanceConfig: file, GithubAppID: 1, GitlabUser: "u"}, "gcp", "GitHub only"},
		"GitHub token":           {UserConfig{InstanceConfig: file, GithubUser: "someone"}, "gcp", "needs a GitHub App"},
		"another instance's bot": {UserConfig{InstanceConfig: file, GithubUser: "octoapp"}, "gcp", "needs a GitHub App"},
		"no credentials":         {UserConfig{InstanceConfig: file}, "gcp", "needs a GitHub App"},
		"app and token":          {UserConfig{InstanceConfig: file, GithubUser: "atlantis-gcp", GithubAppID: 1}, "gcp", "needs a GitHub App"},
		"API":                    {UserConfig{InstanceConfig: file, GithubAppID: 1, APISecret: "s"}, "gcp", "doesn't support the API"},
		"drift detection":        {UserConfig{InstanceConfig: file, GithubAppID: 1, EnableDriftDetection: true}, "gcp", "doesn't support the API"},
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
	Ok(t, checkFederationIdentity(main, app))
	Equals(t, "octoapp", app.AppSlug)
	Ok(t, checkFederationIdentity(main, credentials("octoapp")))
	ErrContains(t, "--gh-app-slug", checkFederationIdentity(main, credentials("atlantis-gcp")))

	gcp, err := federation.NewScope(installation, "gcp")
	Ok(t, err)
	ErrContains(t, `belongs to "octoapp"`, checkFederationIdentity(gcp, credentials("")))
	ErrContains(t, `belongs to "octoapp"`, checkFederationIdentity(gcp, credentials("atlantis-gcp")))
	ErrContains(t, "needs a GitHub App", checkFederationIdentity(main, &github.UserCredentials{User: "octoapp"}))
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

	newServer := func(instance string, credentials UserConfig) (*Server, error) {
		repoConfig := filepath.Join(t.TempDir(), "repos.yaml")
		Ok(t, os.WriteFile(repoConfig, []byte("instance: "+instance+"\n"), 0o600))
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
			InstanceConfig:      writeInstallationMap(t, "shared_command: atlantis\n"+testInstallationMap),
		}, Config{
			KubeClient:      kubedbtest.FakeClient(t),
			AtlantisVersion: "test",
		})
	}

	app := UserConfig{GithubAppID: 1, GithubAppKey: testdata.PrivateKey}
	s, err := newServer("main", app)
	Ok(t, err)
	controller := s.VCSEventsController
	Assert(t, controller.Federation != nil && controller.Federation.Map.IsApp("atlantis-gcp[bot]"), "commands from other instances' apps must be ignored")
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
}
