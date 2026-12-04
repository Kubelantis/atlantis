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

func TestValidateInstancesCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "installation.yaml")
	Ok(t, os.WriteFile(path, []byte("instances:\n  prod: {owned_dirs: ['^prod/'], bot: prod-bot}\n"), 0o600))

	var stdout bytes.Buffer
	command := (&ValidateInstancesCmd{Stdout: &stdout}).Init()
	command.SetArgs([]string{path})
	Ok(t, command.Execute())
	Assert(t, strings.Contains(stdout.String(), "valid"), "output = %q", stdout.String())
	Assert(t, strings.Contains(stdout.String(), "prod"), "output = %q", stdout.String())
}

func TestValidateInstancesCommandRejectsInvalidMap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "installation.yaml")
	Ok(t, os.WriteFile(path, []byte("instances:\n  prod: {owned_dirs: ['prod/'], bot: prod-bot}\n"), 0o600))

	command := (&ValidateInstancesCmd{Stdout: &bytes.Buffer{}}).Init()
	command.SetArgs([]string{path})
	ErrContains(t, "anchored", command.Execute())
}

func TestValidateInstancesCommandRequiresOneFile(t *testing.T) {
	command := (&ValidateInstancesCmd{Stdout: &bytes.Buffer{}}).Init()
	command.SetArgs(nil)
	ErrContains(t, "accepts 1 arg", command.Execute())
}
