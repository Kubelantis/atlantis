// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package github_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/vcs/github"
	"github.com/runatlantis/atlantis/server/logging"
	. "github.com/runatlantis/atlantis/testing"
)

var federationRepo = models.Repo{FullName: "octocat/repo", Owner: "octocat", Name: "repo", VCSHost: models.VCSHost{Type: models.Github, Hostname: "github.com"}}

func newFederationClient(t *testing.T, config github.Config, handler http.HandlerFunc) *github.Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(disableSSLVerification())
	client, err := github.New(strings.TrimPrefix(server.URL, "https://"), &github.UserCredentials{User: "user", Token: "pass"}, config, 0, logging.NewNoopLogger(t))
	Ok(t, err)
	return client
}

func TestClient_LatestStatuses(t *testing.T) {
	const path = "/api/v3/repos/octocat/repo/commits/abc/statuses"
	pages := 0
	client := newFederationClient(t, github.Config{}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		pages++
		if r.URL.Query().Get("page") != "2" {
			w.Header().Set("Link", fmt.Sprintf(`<https://%s%s?page=2>; rel="next"`, r.Host, path))
			w.Write([]byte(`[
				{"context": "a/apply", "state": "pending", "creator": {"login": "a[bot]"}},
				{"context": "a/apply", "state": "success", "creator": {"login": "old[bot]"}},
				{"context": "a/apply: dir", "state": "success", "creator": {"login": "a[bot]"}}]`)) // nolint: errcheck
			return
		}
		w.Write([]byte(`[{"context": "a/plan", "state": "success", "creator": {"login": "a[bot]"}}, {"context": "a/apply", "state": "failure", "creator": null}]`)) // nolint: errcheck
	})

	latest, err := client.LatestStatuses(logging.NewNoopLogger(t), federationRepo, "abc", []string{"a/plan", "a/apply", "b/plan"})
	Ok(t, err)
	Equals(t, map[string]models.ReportedStatus{
		"a/apply": {Creator: "a[bot]"},
		"a/plan":  {Success: true, Creator: "a[bot]"},
	}, latest)
	Equals(t, 2, pages)

	// Later pages only hold older statuses, so it stops once all are found.
	_, err = client.LatestStatuses(logging.NewNoopLogger(t), federationRepo, "abc", []string{"a/apply"})
	Ok(t, err)
	Equals(t, 3, pages)

	_, err = client.LatestStatuses(logging.NewNoopLogger(t), federationRepo, "unknown", []string{"a/apply"})
	ErrContains(t, "listing commit statuses", err)
}

// Only the apply checks of the other instances are ignored: their failed plans
// and other checks named alike still block.
func TestClient_PullIsMergeable_OtherInstances(t *testing.T) {
	prJSON, err := os.ReadFile("testdata/pull-request.json")
	Ok(t, err)
	pull := strings.Replace(string(prJSON), `"mergeable_state": "clean"`, `"mergeable_state": "blocked"`, 1)
	rollup, err := os.ReadFile("testdata/pull-request-mergeability/ruleset-atlantis-apply-pending.json")
	Ok(t, err)

	for required, expected := range map[string]struct{ alone, federated bool }{
		"atlantis-gcp/apply":              {false, true},
		"atlantis-eu/apply":               {true, true},
		"atlantis-eu/apply: dir/default":  {true, true},
		"atlantis-gcp/apply: dir/default": {false, true},
		"atlantis-gcp/plan":               {false, false},
		"atlantis-gcp/policy_check":       {false, false},
		"atlantis-gcp/apply-extra":        {false, false},
		"atlantis-gcp-old/apply":          {false, false},
	} {
		t.Run(required, func(t *testing.T) {
			// atlantis/apply is both the required and the pending check in the file.
			response := strings.ReplaceAll(string(rollup), "atlantis/apply", required)
			for name, c := range map[string]struct {
				others []string
				exp    bool
			}{"alone": {nil, expected.alone}, "federated": {[]string{"atlantis-gcp", "atlantis-default"}, expected.federated}} {
				client := newFederationClient(t, github.Config{AllowMergeableBypassApply: true, OtherInstances: c.others}, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/graphql" {
						w.Write([]byte(response)) // nolint: errcheck
						return
					}
					w.Write([]byte(pull)) // nolint: errcheck
				})
				status, err := client.PullIsMergeable(logging.NewNoopLogger(t), federationRepo, models.PullRequest{Num: 1}, "atlantis-eu", []string{""})
				Ok(t, err)
				Assert(t, status.IsMergeable == c.exp, "%s: expected mergeable to be %t, got %+v", name, c.exp, status)
			}
		})
	}
}

func TestClient_MergePull_HeadCommit(t *testing.T) {
	repo, err := os.ReadFile("testdata/repo.json")
	Ok(t, err)
	var sent map[string]any
	client := newFederationClient(t, github.Config{}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.Write(repo) // nolint: errcheck
			return
		}
		sent = nil
		Ok(t, json.NewDecoder(r.Body).Decode(&sent))
		w.Write([]byte(`{"merged": true}`)) // nolint: errcheck
	})
	pull := models.PullRequest{BaseRepo: federationRepo, Num: 1}

	Ok(t, client.MergePull(logging.NewNoopLogger(t), pull, models.PullRequestOptions{HeadCommit: "abc"}))
	Equals(t, any("abc"), sent["sha"])
	Ok(t, client.MergePull(logging.NewNoopLogger(t), pull, models.PullRequestOptions{}))
	_, ok := sent["sha"]
	Assert(t, !ok, "sha must only be sent when a head commit is given")
}
