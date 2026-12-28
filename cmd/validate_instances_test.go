// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/runatlantis/atlantis/testing"
)

func TestValidateInstances(t *testing.T) {
	file := filepath.Join(t.TempDir(), "installation.yaml")
	run := func(content string) (string, error) {
		Ok(t, os.WriteFile(file, []byte(content), 0o600))
		var stdout bytes.Buffer
		c := (&ValidateInstancesCmd{Stdout: &stdout}).Init()
		c.SilenceErrors = true
		c.SetArgs([]string{file})
		err := c.Execute()
		return stdout.String(), err
	}

	out, err := run(`shared_command: atlantis
default_instance: main
instances:
  main: { owned_dirs: ['^aws/'], bot: atlantis-main }
  gcp:  { owned_dirs: ['^gcp/', '^google/'], user: Atlantis-GCP }
`)
	Ok(t, err)
	Equals(t, `INSTANCE  COMMAND        GITHUB ACCOUNT      OWNED DIRECTORIES
gcp       atlantis-gcp   atlantis-gcp        ^gcp/ ^google/
main      atlantis-main  atlantis-main[bot]  ^aws/ (everything else)

Every instance also answers to "atlantis".

Automerge: off.

SHA-256: 9f74030f7f89778a06310e7911688b269ddc3f4f66bbfe4ebaae8c7c27a2f82f
`, out)

	out, err = run("automerge: { enabled: true, method: squash, disable_label: hold }\ndefault_instance: a\ninstances:\n  a: { bot: app-a }\n")
	Ok(t, err)
	Assert(t, strings.Contains(out, "Automerge: on, method squash, except with label \"hold\".\n"), "got %s", out)

	out, err = run("instances:\n  gcp: { owned_dirs: ['^gcp/'], bot: atlantis-gcp }\n")
	Assert(t, err != nil && strings.Contains(err.Error(), "default_instance is required"), "got %v", err)
	Equals(t, "", out)
}
