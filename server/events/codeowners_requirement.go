// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/runatlantis/atlantis/server/events/models"
)

var codeOwnersLocations = []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

type codeOwnerRule struct {
	pattern string
	owners  []string
}

func parseCodeOwners(content []byte) ([]codeOwnerRule, error) {
	var rules []codeOwnerRule
	for lineNumber, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("CODEOWNERS line %d must contain a pattern and at least one owner", lineNumber+1)
		}
		pattern := strings.TrimPrefix(fields[0], "/")
		if strings.HasSuffix(pattern, "/") {
			pattern += "**"
		}
		if !strings.Contains(pattern, "/") {
			pattern = "**/" + pattern
		}
		if !doublestar.ValidatePattern(pattern) {
			return nil, fmt.Errorf("CODEOWNERS line %d contains invalid pattern %q", lineNumber+1, fields[0])
		}
		owners := make([]string, 0, len(fields)-1)
		for _, owner := range fields[1:] {
			if strings.HasPrefix(owner, "#") {
				break
			}
			if !strings.HasPrefix(owner, "@") {
				return nil, fmt.Errorf("CODEOWNERS line %d contains unsupported owner %q", lineNumber+1, owner)
			}
			owners = append(owners, strings.TrimPrefix(owner, "@"))
		}
		if len(owners) == 0 {
			return nil, fmt.Errorf("CODEOWNERS line %d must contain at least one owner", lineNumber+1)
		}
		rules = append(rules, codeOwnerRule{pattern: pattern, owners: owners})
	}
	return rules, nil
}

func codeOwnersForFile(rules []codeOwnerRule, filename string) []string {
	filename = path.Clean(strings.TrimPrefix(strings.ReplaceAll(filename, `\`, "/"), "./"))
	var owners []string
	for _, rule := range rules {
		matched, _ := doublestar.Match(rule.pattern, filename)
		if matched {
			owners = rule.owners
		}
	}
	return owners
}

// EvaluateCodeOwners requires every modified file that has an owner rule to
// have a current-head approval from one of its users or teams. Unmatched files
// do not invent an owner requirement.
func EvaluateCodeOwners(content []byte, modifiedFiles []string, approvals []models.PullApproval, author, headCommit string) error {
	rules, err := parseCodeOwners(content)
	if err != nil {
		return err
	}
	for _, filename := range modifiedFiles {
		owners := codeOwnersForFile(rules, filename)
		if len(owners) == 0 {
			continue
		}
		approved := false
		for _, approval := range approvals {
			if strings.EqualFold(approval.Username, author) || approval.AccountID == "" || approval.HeadCommit == "" || approval.HeadCommit != headCommit {
				continue
			}
			for _, owner := range owners {
				if strings.Contains(owner, "/") {
					if slices.ContainsFunc(approval.Teams, func(team string) bool { return strings.EqualFold(team, owner) }) {
						approved = true
						break
					}
				} else if strings.EqualFold(approval.Username, owner) {
					approved = true
					break
				}
			}
			if approved {
				break
			}
		}
		if !approved {
			return fmt.Errorf("modified file %q requires a current CODEOWNERS approval from %s", filename, strings.Join(owners, ", "))
		}
	}
	return nil
}
