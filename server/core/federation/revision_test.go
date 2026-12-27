// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package federation_test

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	tallyprom "github.com/uber-go/tally/v4/prometheus"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/federation"
	"github.com/runatlantis/atlantis/server/logging"
	"github.com/runatlantis/atlantis/server/metrics"
	. "github.com/runatlantis/atlantis/testing"
)

const hashedMapYAML = `shared_command: atlantis
default_instance: main
automerge: { enabled: true, method: squash, disable_label: hold }
instances:
  main: { bot: atlantis-main }
  gcp: { owned_dirs: ['^gcp/', '^google/'], user: atlantis-gcp }
`

func hash(t *testing.T, yaml string) string {
	t.Helper()
	m, err := federation.Parse([]byte(yaml))
	Ok(t, err)
	return m.Hash()
}

func TestHash_SameMeaning(t *testing.T) {
	exp := hash(t, hashedMapYAML)
	// Instances of different versions must agree, so a change here needs a
	// good reason.
	Equals(t, "7efca41e2fd47dc13a51b80fb3098a06f0dfed34b36c1e3a8b1101461c8d133b", exp)
	for name, yaml := range map[string]string{
		"comment":          "# who owns what\n" + hashedMapYAML,
		"dirs reordered":   strings.Replace(hashedMapYAML, `'^gcp/', '^google/'`, `"^google/", "^gcp/"`, 1),
		"dir twice":        strings.Replace(hashedMapYAML, `'^gcp/',`, `'^gcp/', '^gcp/',`, 1),
		"defaults spelled": strings.Replace(hashedMapYAML, "bot: atlantis-main", "bot: 'Atlantis-Main[bot]', owned_dirs: [], executable_name: atlantis-main, vcs_status_name: atlantis-main", 1),
		"keys reordered": `instances:
  gcp:
    user: Atlantis-GCP
    owned_dirs:
      - ^gcp/
      - ^google/
  main:
    bot: atlantis-main
automerge:
  disable_label: hold
  method: squash
  enabled: true
default_instance: main
shared_command: atlantis
`,
	} {
		Assert(t, hash(t, yaml) == exp, "%s must not change the hash", name)
	}
}

func TestHash_OtherMeaning(t *testing.T) {
	seen := map[string]string{hash(t, hashedMapYAML): "original"}
	for _, change := range [][2]string{
		{"shared_command: atlantis\n", ""},
		{"default_instance: main", "default_instance: gcp"},
		{"enabled: true, method: squash, disable_label: hold", "enabled: false"},
		{"method: squash", "method: merge"},
		{"disable_label: hold", "disable_label: wait"},
		{"bot: atlantis-main", "user: atlantis-main"},
		{"bot: atlantis-main", "bot: other"},
		{"user: atlantis-gcp", "user: other"},
		{"'^google/'", "'^goog/'"},
		{", '^google/'", ""},
		{"user: atlantis-gcp", "user: atlantis-gcp, executable_name: tf-gcp"},
		{"user: atlantis-gcp", "user: atlantis-gcp, vcs_status_name: tf-gcp"},
		{"user: atlantis-gcp", "user: atlantis-gcp, address: 'https://gcp.internal'"},
		{"  gcp:", "  google:"},
		{"instances:\n  main: { bot: atlantis-main }", "instances:\n  aws: { owned_dirs: ['^aws/'], bot: atlantis-aws }\n  main: { bot: atlantis-main }"},
	} {
		yaml := strings.Replace(hashedMapYAML, change[0], change[1], 1)
		Assert(t, yaml != hashedMapYAML, "%q changes nothing", change[0])
		// The default instance can stay without owned_dirs only if it's still the default.
		if change[1] == "default_instance: gcp" {
			yaml = strings.Replace(yaml, "main: { ", "main: { owned_dirs: ['^main/'], ", 1)
		}
		h := hash(t, yaml)
		Assert(t, seen[h] == "", "%q has the same hash as %q", change[1], seen[h])
		seen[h] = change[1]
	}
}

func TestRevision_Report(t *testing.T) {
	scope, reporter, closer, err := metrics.NewScope(valid.Metrics{Prometheus: &valid.Prometheus{Endpoint: "/metrics"}}, logging.NewNoopLogger(t), "atlantis")
	Ok(t, err)
	m, err := federation.Parse([]byte(strings.ReplaceAll(hashedMapYAML, "  gcp:", "  gcp-prod:")))
	Ok(t, err)
	s, err := federation.NewScope(m, "gcp-prod")
	Ok(t, err)

	s.Revision().Report(scope)
	Ok(t, closer.Close()) // Flushes.

	w := httptest.NewRecorder()
	reporter.(tallyprom.Reporter).HTTPHandler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body, err := io.ReadAll(w.Result().Body)
	Ok(t, err)
	// Atlantis replaces hyphens in the labels of all metrics.
	exp := `atlantis_federation_installation_map_info{federation_instance="gcp_prod",sha256="` + m.Hash() + `"} 1`
	Assert(t, strings.Contains(string(body), exp+"\n"), "expected %s in:\n%s", exp, body)
}
