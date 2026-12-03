// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

// Package instance parses the operator-owned installation map used by
// path-owned multi-instance Atlantis deployments.
package instance

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"
)

var instanceNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Installation is the complete operator-owned map mounted into every
// instance serving a repository.
type Installation struct {
	Instances map[string]Entry `yaml:"instances" json:"instances"`
}

// Entry configures one independently deployed Atlantis instance.
type Entry struct {
	OwnedDirs      []string `yaml:"owned_dirs" json:"owned_dirs"`
	Bot            string   `yaml:"bot" json:"bot"`
	Approvers      []string `yaml:"approvers,omitempty" json:"approvers,omitempty"`
	ExecutableName string   `yaml:"executable_name,omitempty" json:"executable_name,omitempty"`
	StatusName     string   `yaml:"status_name,omitempty" json:"status_name,omitempty"`
}

// Scope is the immutable, validated identity and directory boundary for one
// selected instance.
type Scope struct {
	Name           string
	Bot            string
	Approvers      []string
	ExecutableName string
	StatusName     string
	ownedDirs      []*regexp.Regexp
}

// Names returns the declared instance names in stable order.
func (i Installation) Names() []string {
	names := make([]string, 0, len(i.Instances))
	for name := range i.Instances {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Load reads and validates an installation map.
func Load(filename string) (*Installation, error) {
	data, err := os.ReadFile(filename) // nolint:gosec -- operator-selected config file
	if err != nil {
		return nil, fmt.Errorf("reading instance configuration %q: %w", filename, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("instance configuration %q is empty", filename)
	}

	var installation Installation
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&installation); err != nil {
		return nil, fmt.Errorf("parsing instance configuration %q: %w", filename, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parsing instance configuration %q: %w", filename, err)
	} else if err == nil {
		return nil, fmt.Errorf("parsing instance configuration %q: multiple YAML documents are not supported", filename)
	}

	if err := installation.Validate(); err != nil {
		return nil, fmt.Errorf("validating instance configuration %q: %w", filename, err)
	}
	return &installation, nil
}

// Validate checks identities and proves the configured ownership prefixes do
// not overlap. Requiring anchored expressions with distinct literal prefixes
// keeps this check conservative: expressions whose separation cannot be
// established are rejected instead of risking two owners.
func (i Installation) Validate() error {
	if len(i.Instances) == 0 {
		return errors.New("instances must contain at least one entry")
	}

	names := make([]string, 0, len(i.Instances))
	for name := range i.Instances {
		names = append(names, name)
	}
	sort.Strings(names)

	type ownerPattern struct {
		instance string
		expr     string
		prefix   string
	}
	var ownership []ownerPattern
	usedBots := make(map[string]string)
	usedExecutables := make(map[string]string)
	usedStatuses := make(map[string]string)

	for _, name := range names {
		entry := i.Instances[name]
		if !instanceNamePattern.MatchString(name) {
			return fmt.Errorf("instance name %q must match %s", name, instanceNamePattern)
		}
		if strings.TrimSpace(entry.Bot) == "" {
			return fmt.Errorf("instance %q bot is required", name)
		}
		if len(entry.OwnedDirs) == 0 {
			return fmt.Errorf("instance %q owned_dirs must contain at least one expression", name)
		}

		executable := effectiveExecutable(name, entry)
		status := effectiveStatus(name, entry)
		if strings.TrimSpace(executable) == "" {
			return fmt.Errorf("instance %q executable_name must not be empty", name)
		}
		if strings.ContainsAny(executable, " \t\r\n") {
			return fmt.Errorf("instance %q executable_name %q must be one word", name, executable)
		}
		if strings.TrimSpace(status) == "" {
			return fmt.Errorf("instance %q status_name must not be empty", name)
		}

		if previous, ok := usedBots[strings.ToLower(entry.Bot)]; ok {
			return fmt.Errorf("instances %q and %q use the same bot %q", previous, name, entry.Bot)
		}
		usedBots[strings.ToLower(entry.Bot)] = name
		if previous, ok := usedExecutables[strings.ToLower(executable)]; ok {
			return fmt.Errorf("instances %q and %q use the same executable_name %q", previous, name, executable)
		}
		usedExecutables[strings.ToLower(executable)] = name
		if previous, ok := usedStatuses[strings.ToLower(status)]; ok {
			return fmt.Errorf("instances %q and %q use the same status_name %q", previous, name, status)
		}
		usedStatuses[strings.ToLower(status)] = name

		seenApprovers := make(map[string]bool)
		for _, approver := range entry.Approvers {
			if strings.TrimSpace(approver) == "" {
				return fmt.Errorf("instance %q approvers must not contain an empty account ID", name)
			}
			if seenApprovers[approver] {
				return fmt.Errorf("instance %q approvers contains duplicate account ID %q", name, approver)
			}
			seenApprovers[approver] = true
		}

		for index, expression := range entry.OwnedDirs {
			if !strings.HasPrefix(expression, "^") {
				return fmt.Errorf("instance %q owned_dirs[%d] %q must be anchored with ^", name, index, expression)
			}
			if _, err := regexp.Compile(expression); err != nil {
				return fmt.Errorf("instance %q owned_dirs[%d] %q is invalid: %w", name, index, expression, err)
			}
			prefixRegexp, err := regexp.Compile(strings.TrimPrefix(expression, "^"))
			if err != nil {
				return fmt.Errorf("instance %q owned_dirs[%d] %q is invalid: %w", name, index, expression, err)
			}
			prefix, _ := prefixRegexp.LiteralPrefix()
			prefix = strings.TrimPrefix(filepath.ToSlash(prefix), "./")
			if prefix == "" {
				return fmt.Errorf("instance %q owned_dirs[%d] %q must have a literal repository-relative prefix so overlap can be checked", name, index, expression)
			}
			if filepath.IsAbs(prefix) || prefix == ".." || strings.HasPrefix(prefix, "../") {
				return fmt.Errorf("instance %q owned_dirs[%d] %q must be repository-relative", name, index, expression)
			}
			ownership = append(ownership, ownerPattern{instance: name, expr: expression, prefix: prefix})
		}
	}

	for left := 0; left < len(ownership); left++ {
		for right := left + 1; right < len(ownership); right++ {
			a, b := ownership[left], ownership[right]
			if a.instance == b.instance {
				continue
			}
			if strings.HasPrefix(a.prefix, b.prefix) || strings.HasPrefix(b.prefix, a.prefix) {
				return fmt.Errorf("owned_dirs overlap or cannot be proven disjoint between instances %q (%q) and %q (%q)", a.instance, a.expr, b.instance, b.expr)
			}
		}
	}
	return nil
}

// Select returns the validated scope for name.
func (i Installation) Select(name string) (*Scope, error) {
	if err := i.Validate(); err != nil {
		return nil, err
	}
	entry, ok := i.Instances[name]
	if !ok {
		return nil, fmt.Errorf("instance %q is not declared in the installation map", name)
	}
	patterns := make([]*regexp.Regexp, 0, len(entry.OwnedDirs))
	for _, expression := range entry.OwnedDirs {
		patterns = append(patterns, regexp.MustCompile(expression))
	}
	return &Scope{
		Name:           name,
		Bot:            entry.Bot,
		Approvers:      slices.Clone(entry.Approvers),
		ExecutableName: effectiveExecutable(name, entry),
		StatusName:     effectiveStatus(name, entry),
		ownedDirs:      patterns,
	}, nil
}

// OwnsDir reports whether dir is a normalized repository-relative directory
// owned by this instance.
func (s *Scope) OwnsDir(dir string) bool {
	if s == nil {
		return true
	}
	dir = strings.ReplaceAll(strings.TrimSpace(dir), `\`, "/")
	if dir == "" || path.IsAbs(dir) {
		return false
	}
	dir = path.Clean(dir)
	if dir == ".." || strings.HasPrefix(dir, "../") {
		return false
	}
	for _, pattern := range s.ownedDirs {
		if pattern.MatchString(dir) {
			return true
		}
	}
	return false
}

func effectiveExecutable(name string, entry Entry) string {
	if entry.ExecutableName != "" {
		return entry.ExecutableName
	}
	return "atlantis-" + name
}

func effectiveStatus(name string, entry Entry) string {
	if entry.StatusName != "" {
		return entry.StatusName
	}
	return "atlantis/" + name
}
