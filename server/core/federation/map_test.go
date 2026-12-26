// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package federation_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runatlantis/atlantis/server/core/federation"
	. "github.com/runatlantis/atlantis/testing"
)

const exampleMap = `
shared_command: atlantis
default_instance: default
instances:
  aws-prod: { owned_dirs: ['^aws/111111111111/'], bot: atlantis-aws-prod }
  aws-eu:   { owned_dirs: ['^aws/222222222222/eu-west-1/'], bot: 'atlantis-aws-eu[bot]' }
  gcp:
    owned_dirs: ['^gcp/']
    bot: atlantis-gcp
    address: https://atlantis-gcp.internal:8443
    executable_name: gcp-plan
    vcs_status_name: tf-gcp
  default:  { bot: atlantis-default }
`

func TestParse_Example(t *testing.T) {
	m, err := federation.Parse([]byte(exampleMap))
	Ok(t, err)
	Equals(t, "atlantis", m.SharedCommand)
	Equals(t, "default", m.DefaultInstance)

	var names []string
	for _, i := range m.Instances() {
		names = append(names, i.Name)
	}
	Equals(t, []string{"aws-eu", "aws-prod", "default", "gcp"}, names)

	eu, ok := m.Instance("aws-eu")
	Assert(t, ok, "aws-eu must be in the map")
	Equals(t, "atlantis-aws-eu", eu.Bot)
	Equals(t, "atlantis-aws-eu", eu.Command)
	Equals(t, "atlantis-aws-eu", eu.StatusName)

	gcp, _ := m.Instance("gcp")
	Equals(t, "gcp-plan", gcp.Command)
	Equals(t, "tf-gcp", gcp.StatusName)
	Equals(t, "https://atlantis-gcp.internal:8443", gcp.Address)

	_, ok = m.Instance("azure")
	Assert(t, !ok, "azure must not be in the map")
}

func TestParse_Automerge(t *testing.T) {
	for content, exp := range map[string]federation.Automerge{
		"":                               {},
		"automerge: { enabled: true }\n": {Enabled: true},
		"automerge: { enabled: true, method: squash, disable_label: hold }\n": {Enabled: true, Method: "squash", DisableLabel: "hold"},
	} {
		m, err := federation.Parse([]byte(content + "default_instance: a\ninstances:\n  a: { bot: b-a }\n"))
		Ok(t, err)
		Equals(t, exp, m.Automerge)
	}
}

func TestOwner(t *testing.T) {
	m, err := federation.Parse([]byte(exampleMap))
	Ok(t, err)
	for dir, exp := range map[string]string{
		"aws/111111111111":               "aws-prod",
		"aws/111111111111/vpc":           "aws-prod",
		"./aws/111111111111/vpc/":        "aws-prod",
		"aws/x/../111111111111/vpc":      "aws-prod",
		"aws/1111111111112/vpc":          "default",
		"aws/222222222222/eu-west-1/rds": "aws-eu",
		"aws/222222222222/us-east-1/rds": "default",
		"gcp":                            "gcp",
		"gcp/network":                    "gcp",
		"gcp-old/network":                "default",
		"modules/gcp/network":            "default",
		".":                              "default",
		"..data":                         "default",
	} {
		owner, ok := m.Owner(dir)
		Assert(t, ok, "%q must have an owner", dir)
		Assert(t, owner == exp, "owner of %q: expected %q, got %q", dir, exp, owner)
	}
	for _, dir := range []string{"", "/gcp", "..", "../gcp", "gcp/../../gcp"} {
		_, ok := m.Owner(dir)
		Assert(t, !ok, "%q is outside the repository and must have no owner", dir)
	}
}

// The default instance can own directories of its own too, and an explicit
// match for another instance always wins over the default.
func TestOwner_DefaultWithOwnedDirs(t *testing.T) {
	m, err := federation.Parse([]byte(`
default_instance: main
instances:
  main: { owned_dirs: ['^aws/'], bot: atlantis-main }
  gcp:  { owned_dirs: ['^gcp/'], bot: atlantis-gcp }
`))
	Ok(t, err)
	for dir, exp := range map[string]string{"aws/a": "main", "gcp/a": "gcp", "other": "main"} {
		owner, _ := m.Owner(dir)
		Equals(t, exp, owner)
	}
}

func TestParse_Invalid(t *testing.T) {
	// entry builds a valid map with one more instance.
	entry := func(instance string) string {
		return "default_instance: default\ninstances:\n  default: { bot: b-default }\n  gcp: { owned_dirs: ['^gcp/'], bot: b-gcp }\n" + instance
	}
	cases := map[string]struct{ in, err string }{
		"empty":                {"", "file is empty"},
		"no instances":         {"default_instance: a\n", "instances must list at least one instance"},
		"unknown key":          {entry("  x: { owned_dir: ['^x/'], bot: b-x }\n"), "owned_dir"},
		"automerge method":     {"automerge: { enabled: true, method: fast }\n" + entry(""), `automerge: method "fast" must be one of merge, rebase, squash`},
		"automerge off":        {"automerge: { method: squash }\n" + entry(""), "need enabled: true"},
		"automerge scalar":     {"automerge: true\n" + entry(""), "rawAutomerge"},
		"unknown top key":      {"unmanaged_dirs: []\n" + entry(""), "unmanaged_dirs"},
		"repeated instance":    {entry("  gcp: { owned_dirs: ['^x/'], bot: b-x }\n"), "gcp"},
		"two documents":        {entry("---\ninstances: {}\n"), "single yaml document"},
		"no default":           {"instances:\n  a: { owned_dirs: ['^a/'], bot: b-a }\n", "default_instance is required"},
		"unknown default":      {"default_instance: b\ninstances:\n  a: { owned_dirs: ['^a/'], bot: b-a }\n", `default_instance "b" is not in instances`},
		"default with address": {"default_instance: a\ninstances:\n  a: { bot: b-a, address: 'https://a' }\n", "default instance can't have an address"},
		"bad name":             {entry("  Prod_1: { owned_dirs: ['^x/'], bot: b-x }\n"), `instance "Prod_1": name must be`},
		"null entry":           {entry("  x:\n"), `instance "x": bot is required`},
		"no bot":               {entry("  x: { owned_dirs: ['^x/'] }\n"), "bot is required"},
		"bad bot":              {entry("  x: { owned_dirs: ['^x/'], bot: '@b-x' }\n"), "is not a GitHub App slug"},
		"no owned_dirs":        {entry("  x: { bot: b-x }\n"), "owned_dirs is required"},
		"bad regex":            {entry("  x: { owned_dirs: ['^x('], bot: b-x }\n"), "missing closing )"},
		"unanchored":           {entry("  x: { owned_dirs: ['x/'], bot: b-x }\n"), "must start with ^"},
		"partly anchored":      {entry("  x: { owned_dirs: ['^x/|y/'], bot: b-x }\n"), "must start with ^"},
		"word boundary":        {entry("  x: { owned_dirs: ['^x\\b'], bot: b-x }\n"), "aren't supported"},
		"never matches":        {entry("  x: { owned_dirs: ['^x$'], bot: b-x }\n"), "can't match any directory"},
		"leading slash":        {entry("  x: { owned_dirs: ['^/x/'], bot: b-x }\n"), "can't match any directory"},
		"overlap":              {entry("  x: { owned_dirs: ['^gcp/prod/'], bot: b-x }\n"), "overlap"},
		"same bot":             {entry("  x: { owned_dirs: ['^x/'], bot: 'B-gcp[bot]' }\n"), `instances "gcp" and "x" have the same bot or user "b-gcp"`},
		"user named like bot":  {entry("  x: { owned_dirs: ['^x/'], user: B-gcp }\n"), `have the same bot or user "b-gcp"`},
		"bot and user":         {entry("  x: { owned_dirs: ['^x/'], bot: b-x, user: u-x }\n"), "bot and user can't both be set"},
		"bad user":             {entry("  x: { owned_dirs: ['^x/'], user: 'u-x[bot]' }\n"), "is not a GitHub username"},
		"same command":         {entry("  x: { owned_dirs: ['^x/'], bot: b-x, executable_name: atlantis-gcp }\n"), `have the same command "atlantis-gcp"`},
		"same status name":     {entry("  x: { owned_dirs: ['^x/'], bot: b-x, vcs_status_name: Atlantis-GCP }\n"), "have the same commit status name"},
		"command is shared":    {"shared_command: atlantis\n" + entry("  x: { owned_dirs: ['^x/'], bot: b-x, executable_name: atlantis }\n"), "is the shared_command"},
		"reserved command":     {entry("  x: { owned_dirs: ['^x/'], bot: b-x, executable_name: run }\n"), `"run" is reserved`},
		"command with space":   {entry("  x: { owned_dirs: ['^x/'], bot: b-x, executable_name: 'my atlantis' }\n"), "executable_name"},
		"reserved shared":      {"shared_command: run\n" + entry(""), "shared_command"},
		"status with slash":    {entry("  x: { owned_dirs: ['^x/'], bot: b-x, vcs_status_name: a/b }\n"), "vcs_status_name"},
		"http address":         {entry("  x: { owned_dirs: ['^x/'], bot: b-x, address: 'http://x' }\n"), "must be https://"},
		"address with path":    {entry("  x: { owned_dirs: ['^x/'], bot: b-x, address: 'https://x/federate' }\n"), "must be https://"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := federation.Parse([]byte(c.in))
			Assert(t, err != nil, "expected an error")
			Assert(t, strings.Contains(err.Error(), c.err), "expected %q in:\n%s", c.err, err)
		})
	}
}

func TestParse_ReportsEveryProblem(t *testing.T) {
	_, err := federation.Parse([]byte("instances:\n  a: { bot: b-a }\n  b: { owned_dirs: ['b/'] }\n"))
	Assert(t, err != nil, "expected an error")
	for _, exp := range []string{"default_instance is required", `"a": owned_dirs is required`, `"b": bot is required`, "must start with ^"} {
		Assert(t, strings.Contains(err.Error(), exp), "expected %q in:\n%s", exp, err)
	}
}

func TestLoad(t *testing.T) {
	file := filepath.Join(t.TempDir(), "installation.yaml")
	_, err := federation.Load(file)
	Assert(t, err != nil, "a missing file must be an error")

	Ok(t, os.WriteFile(file, []byte(exampleMap), 0o600))
	m, err := federation.Load(file)
	Ok(t, err)
	Equals(t, 4, len(m.Instances()))
}

func TestIsCommandAndIsInstanceLogin(t *testing.T) {
	m, err := federation.Parse([]byte("default_instance: a\ninstances:\n  a: { bot: my-app }\n  b: { bot: b-app, executable_name: tf-b, owned_dirs: ['^b/'] }\n  c: { user: C-User_acme, owned_dirs: ['^c/'] }\n"))
	Ok(t, err)
	for _, word := range []string{"atlantis-a", "@my-app", "tf-b", "@b-app", "@c-user_acme"} {
		Assert(t, m.IsCommand(word), "%q invokes an instance", word)
	}
	for _, word := range []string{"", "@", "atlantis", "atlantis-b", "my-app", "@a", "@c-user_acme[bot]"} {
		Assert(t, !m.IsCommand(word), "%q invokes no instance", word)
	}
	for _, login := range []string{"my-app[bot]", "B-App[bot]", "c-user_acme", "C-User_acme"} {
		Assert(t, m.IsInstanceLogin(login), "%q is an instance's account", login)
	}
	for _, login := range []string{"", "[bot]", "my-app", "other[bot]", "c-user_acme[bot]"} {
		Assert(t, !m.IsInstanceLogin(login), "%q is not an instance's account", login)
	}
}
