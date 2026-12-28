// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package federation

import (
	"regexp"
	"testing"

	. "github.com/runatlantis/atlantis/testing"
)

func TestOverlap(t *testing.T) {
	cases := []struct {
		a, b string
		exp  bool
	}{
		{`^aws/`, `^gcp/`, false},
		{`^aws/`, `^aws/`, true},
		{`^aws/`, `^aws/prod/`, true},
		{`^aws/1/`, `^aws/10/`, false},
		{`^aws/1`, `^aws/10/`, true},
		{`^aws/[^/]+/prod/`, `^aws/[^/]+/dev/`, false},
		{`^aws/[^/]+/prod/`, `^aws/1/`, true},
		{`^aws/.*/prod/`, `^aws/1/dev/`, true},
		{`^aws/[0-9]{12}/`, `^aws/shared/`, false},
		{`^aws/[0-9]{12}/`, `^aws/1{12}/`, true},
		{`^aws/[0-9]{12}/`, `^aws/1{11}/`, false},
		{`^(aws|gcp)/`, `^(azure|gcp)/`, true},
		{`^(aws|gcp)/`, `^azure/`, false},
		{`^aws/$`, `^aws/prod/`, false},
		{`^aws/$`, `^aws/`, true},
		{`^aws/prod/$`, `^aws/[a-z]+/$`, true},
		{`(?i)^aws/`, `^AWS/`, true},
		{`(?i)^k/`, "^\u212a/", true},
		{`^aws/`, `^AWS/`, false},
		{`^.`, `^é/`, true},
		{`^[^a]`, `^a/`, false},
		{`^a(b|c)*d/`, `^abcbcd/`, true},
		{`^a(b|c)*d/`, `^abcbce/`, false},
	}
	for _, c := range cases {
		for _, order := range [][2]string{{c.a, c.b}, {c.b, c.a}} {
			example, ok := overlap(order[0], order[1])
			Assert(t, ok == c.exp, "overlap(%s, %s): expected %t, got %t", order[0], order[1], c.exp, ok)
			if ok {
				for _, expr := range order {
					Assert(t, regexp.MustCompile(expr).MatchString(example), "example %q must match %s", example, expr)
				}
			}
		}
	}
}
