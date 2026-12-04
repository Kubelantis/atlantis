// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package instance_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runatlantis/atlantis/server/core/instance"
)

func writeInstallation(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "installation.yaml")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadSelectDerivesIdentityAndOwnsDirectories(t *testing.T) {
	path := writeInstallation(t, `
instances:
  dev:
    owned_dirs: ['^envs/dev(?:/|$)']
    bot: atlantis-dev-bot
  prod:
    owned_dirs: ['^envs/prod(?:/|$)']
    bot: atlantis-prod-bot
`)

	installation, err := instance.Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	scope, err := installation.Select("prod")
	if err != nil {
		t.Fatalf("Select() error = %v", err)
	}

	if scope.Name != "prod" || scope.Bot != "atlantis-prod-bot" {
		t.Fatalf("selected identity = %#v", scope)
	}
	if scope.ExecutableName != "atlantis-prod" {
		t.Fatalf("ExecutableName = %q", scope.ExecutableName)
	}
	if scope.StatusName != "atlantis/prod" {
		t.Fatalf("StatusName = %q", scope.StatusName)
	}

	for _, dir := range []string{"envs/prod", "envs/prod/network", `envs\prod\network`} {
		if !scope.OwnsDir(dir) {
			t.Errorf("OwnsDir(%q) = false", dir)
		}
	}
	for _, dir := range []string{".", "envs/dev", "envs/production", "../envs/prod", "/envs/prod"} {
		if scope.OwnsDir(dir) {
			t.Errorf("OwnsDir(%q) = true", dir)
		}
	}
}

func TestLoadAllowsExplicitCommandAndStatusNames(t *testing.T) {
	path := writeInstallation(t, `
instances:
  prod:
    owned_dirs: ['^envs/prod/']
    bot: prod-bot
    executable_name: infra-prod
    status_name: infrastructure/prod
`)

	installation, err := instance.Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	scope, err := installation.Select("prod")
	if err != nil {
		t.Fatalf("Select() error = %v", err)
	}
	if scope.ExecutableName != "infra-prod" || scope.StatusName != "infrastructure/prod" {
		t.Fatalf("selected identity = %#v", scope)
	}
}

func TestLoadRejectsInvalidInstallationMaps(t *testing.T) {
	tests := []struct {
		name     string
		yaml     string
		contains string
	}{
		{
			name: "duplicate instance key",
			yaml: `instances:
  prod: {owned_dirs: ['^prod/'], bot: prod-a}
  prod: {owned_dirs: ['^prod/'], bot: prod-b}
`,
			contains: "prod",
		},
		{
			name:     "invalid instance name",
			yaml:     "instances:\n  Prod: {owned_dirs: ['^prod/'], bot: prod-bot}\n",
			contains: "instance name",
		},
		{
			name:     "missing bot",
			yaml:     "instances:\n  prod: {owned_dirs: ['^prod/']}\n",
			contains: "bot",
		},
		{
			name:     "removed approvers option",
			yaml:     "instances:\n  prod: {owned_dirs: ['^prod/'], bot: prod-bot, approvers: ['42']}\n",
			contains: "field approvers not found",
		},
		{
			name:     "missing owned directories",
			yaml:     "instances:\n  prod: {bot: prod-bot}\n",
			contains: "owned_dirs",
		},
		{
			name:     "unanchored directory expression",
			yaml:     "instances:\n  prod: {owned_dirs: ['prod/'], bot: prod-bot}\n",
			contains: "anchored",
		},
		{
			name:     "invalid directory expression",
			yaml:     "instances:\n  prod: {owned_dirs: ['^prod/['], bot: prod-bot}\n",
			contains: "owned_dirs",
		},
		{
			name: "shared bot",
			yaml: `instances:
  dev: {owned_dirs: ['^dev/'], bot: shared}
  prod: {owned_dirs: ['^prod/'], bot: shared}
`,
			contains: "bot",
		},
		{
			name: "shared command",
			yaml: `instances:
  dev: {owned_dirs: ['^dev/'], bot: dev-bot, executable_name: infra}
  prod: {owned_dirs: ['^prod/'], bot: prod-bot, executable_name: infra}
`,
			contains: "executable",
		},
		{
			name: "shared status",
			yaml: `instances:
  dev: {owned_dirs: ['^dev/'], bot: dev-bot, status_name: infra}
  prod: {owned_dirs: ['^prod/'], bot: prod-bot, status_name: infra}
`,
			contains: "status",
		},
		{
			name: "overlapping directories",
			yaml: `instances:
  prod: {owned_dirs: ['^envs/prod/'], bot: prod-bot}
  prod-app: {owned_dirs: ['^envs/prod/app/'], bot: prod-app-bot}
`,
			contains: "overlap",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := instance.Load(writeInstallation(t, tt.yaml))
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tt.contains)) {
				t.Fatalf("Load() error = %v, want containing %q", err, tt.contains)
			}
		})
	}
}

func TestSelectRejectsUnknownInstance(t *testing.T) {
	installation, err := instance.Load(writeInstallation(t, `
instances:
  prod: {owned_dirs: ['^prod/'], bot: prod-bot}
`))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	_, err = installation.Select("dev")
	if err == nil || !strings.Contains(err.Error(), "dev") {
		t.Fatalf("Select() error = %v", err)
	}
}
