// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runatlantis/atlantis/server"
	"github.com/runatlantis/atlantis/server/core/config/valid"
)

func writeInstanceConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "installation.yaml")
	if err := os.WriteFile(path, []byte("instances:\n  prod: {owned_dirs: ['^prod/'], bot: prod-bot}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigureInstanceKeepsLegacyMode(t *testing.T) {
	userConfig := server.UserConfig{ExecutableName: "atlantis", VCSStatusName: "atlantis"}
	scope, err := server.ConfigureInstance(&userConfig, valid.GlobalCfg{})
	if err != nil || scope != nil {
		t.Fatalf("ConfigureInstance() = %#v, %v", scope, err)
	}
	if userConfig.ExecutableName != "atlantis" || userConfig.VCSStatusName != "atlantis" {
		t.Fatalf("legacy config mutated: %#v", userConfig)
	}
}

func TestConfigureInstanceRequiresInstallationMap(t *testing.T) {
	userConfig := server.UserConfig{}
	_, err := server.ConfigureInstance(&userConfig, valid.GlobalCfg{Instance: "prod"})
	if err == nil || !strings.Contains(err.Error(), "instance-config") {
		t.Fatalf("ConfigureInstance() error = %v", err)
	}
}

func TestConfigureInstanceDerivesNamesAndValidatesBot(t *testing.T) {
	userConfig := server.UserConfig{InstanceConfig: writeInstanceConfig(t), GithubUser: "prod-bot"}
	scope, err := server.ConfigureInstance(&userConfig, valid.GlobalCfg{Instance: "prod"})
	if err != nil {
		t.Fatalf("ConfigureInstance() error = %v", err)
	}
	if scope == nil || userConfig.ExecutableName != "atlantis-prod" || userConfig.VCSStatusName != "atlantis/prod" {
		t.Fatalf("scope = %#v, config = %#v", scope, userConfig)
	}
}

func TestConfigureInstanceRejectsBotMismatch(t *testing.T) {
	userConfig := server.UserConfig{InstanceConfig: writeInstanceConfig(t), GithubUser: "another-bot"}
	_, err := server.ConfigureInstance(&userConfig, valid.GlobalCfg{Instance: "prod"})
	if err == nil || !strings.Contains(err.Error(), "another-bot") {
		t.Fatalf("ConfigureInstance() error = %v", err)
	}
}
