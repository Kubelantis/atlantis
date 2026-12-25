// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package federation_test

import (
	"testing"

	"github.com/runatlantis/atlantis/server/core/federation"
	. "github.com/runatlantis/atlantis/testing"
)

func TestScope(t *testing.T) {
	m, err := federation.Parse([]byte(exampleMap))
	Ok(t, err)

	_, err = federation.NewScope(m, "azure")
	ErrEquals(t, `instance "azure" is not in the installation map, which has aws-eu, aws-prod, default, gcp`, err)

	gcp, err := federation.NewScope(m, "gcp")
	Ok(t, err)
	Assert(t, gcp.Owns("gcp/network"), "gcp owns its directories")
	Assert(t, !gcp.Owns("aws/111111111111"), "gcp doesn't own aws-prod's directories")
	Assert(t, !gcp.Owns("other"), "gcp doesn't own unlisted directories")
	Assert(t, !gcp.Owns("../gcp"), "nobody owns directories outside the repository")

	fallback, err := federation.NewScope(m, "default")
	Ok(t, err)
	Assert(t, fallback.Owns("other"), "the default instance owns unlisted directories")
	Assert(t, !fallback.Owns("gcp/network"), "the default instance doesn't own listed directories")

	Equals(t, []string{"atlantis-aws-eu", "atlantis-aws-prod", "atlantis-default"}, gcp.OtherStatusNames())

	Ok(t, gcp.CheckApp("atlantis-gcp"))
	Ok(t, gcp.CheckApp("atlantis-gcp[bot]"))
	ErrEquals(t, `the GitHub App key belongs to "atlantis-default", but the bot of instance "gcp" is "atlantis-gcp"`, gcp.CheckApp("atlantis-default"))
}

func TestScope_CheckUser(t *testing.T) {
	m, err := federation.Parse([]byte("default_instance: a\ninstances:\n  a: { user: Acme-Bot }\n  b: { bot: acme-app, owned_dirs: ['^b/'] }\n"))
	Ok(t, err)
	a, err := federation.NewScope(m, "a")
	Ok(t, err)
	Ok(t, a.CheckUser("acme-bot"))
	Ok(t, a.CheckUser("Acme-Bot"))
	ErrEquals(t, `the GitHub token belongs to "someone", but the user of instance "a" is "acme-bot"`, a.CheckUser("someone"))
	b, err := federation.NewScope(m, "b")
	Ok(t, err)
	Assert(t, b.CheckUser("acme-app") != nil, "a user isn't the app of the same name")
}
