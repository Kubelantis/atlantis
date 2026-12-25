// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package federation

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Scope is the installation map as one instance sees it.
type Scope struct {
	Map      *Map
	Instance Instance
}

// NewScope returns the scope of the instance called name.
func NewScope(m *Map, name string) (*Scope, error) {
	instance, ok := m.Instance(name)
	if !ok {
		return nil, fmt.Errorf("instance %q is not in the installation map, which has %s",
			name, strings.Join(slices.Sorted(maps.Keys(m.instances)), ", "))
	}
	return &Scope{Map: m, Instance: instance}, nil
}

// Owns reports whether this instance owns dir, a directory relative to the
// root of the repository.
func (s *Scope) Owns(dir string) bool {
	owner, ok := s.Map.Owner(dir)
	return ok && owner == s.Instance.Name
}

// OtherStatusNames returns the commit status names of the other instances.
func (s *Scope) OtherStatusNames() []string {
	var names []string
	for _, instance := range s.Map.Instances() {
		if instance.Name != s.Instance.Name {
			names = append(names, instance.StatusName)
		}
	}
	return names
}

// CheckApp returns an error unless slug, the GitHub App an instance's key
// belongs to, is the bot in its map entry.
func (s *Scope) CheckApp(slug string) error {
	if NormalizeBot(slug) != s.Instance.Bot {
		return fmt.Errorf("the GitHub App key belongs to %q, but the bot of instance %q is %q", slug, s.Instance.Name, s.Instance.Bot)
	}
	return nil
}

// CheckUser returns an error unless login, the user an instance's token
// belongs to, is the user in its map entry.
func (s *Scope) CheckUser(login string) error {
	if s.Instance.User == "" || !s.Instance.HasLogin(login) {
		return fmt.Errorf("the GitHub token belongs to %q, but the user of instance %q is %q", login, s.Instance.Name, s.Instance.User)
	}
	return nil
}
