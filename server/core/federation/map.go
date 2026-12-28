// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

// Package federation implements federation mode (ADR 0013): several
// independent Atlantis instances serve one repository, each acting only on the
// directories it owns. The installation map, one file shared by every
// instance, says who owns what.
package federation

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// commandPrefix starts the command and commit status name of an instance whose
// entry doesn't set them.
const commandPrefix = "atlantis-"

var (
	// nameRegex restricts instance names, bots and commands to what is valid
	// both as a GitHub App slug and as the first word of a comment.
	nameRegex = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// userRegex accepts GitHub usernames, including those of enterprise managed
	// users, which end in _<short code>.
	userRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	// statusNameRegex excludes "/", which separates a commit status name from
	// the command it reports on.
	statusNameRegex = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// reservedCommands already mean something else to the comment parser.
	reservedCommands = []string{"run", "terraform"}
	// mergeMethods are the ways GitHub can merge a pull request.
	mergeMethods = []string{"merge", "rebase", "squash"}
)

// rawMap is the YAML schema of the installation map.
type rawMap struct {
	SharedCommand   string                 `yaml:"shared_command"`
	DefaultInstance string                 `yaml:"default_instance"`
	Automerge       rawAutomerge           `yaml:"automerge"`
	Instances       map[string]rawInstance `yaml:"instances"`
}

type rawAutomerge struct {
	Enabled      bool   `yaml:"enabled"`
	Method       string `yaml:"method"`
	DisableLabel string `yaml:"disable_label"`
}

type rawInstance struct {
	OwnedDirs      []string `yaml:"owned_dirs"`
	Bot            string   `yaml:"bot"`
	User           string   `yaml:"user"`
	Address        string   `yaml:"address"`
	ExecutableName string   `yaml:"executable_name"`
	VCSStatusName  string   `yaml:"vcs_status_name"`
}

// Instance is one validated entry of the installation map.
type Instance struct {
	Name string
	// Bot is the slug of the instance's GitHub App, without "[bot]". It's
	// empty if the instance uses a token.
	Bot string
	// User is the GitHub user the instance's token belongs to, in lowercase.
	// It's empty if the instance has a GitHub App.
	User string
	// Command is the instance's own command, "atlantis-<name>" by default.
	Command string
	// StatusName is the instance's commit status name, "atlantis-<name>" by
	// default.
	StatusName string
	// Address is where other instances forward events to. It's empty unless
	// GitHub can't reach the instance.
	Address string
	// OwnedDirs are the expressions for the directories the instance owns.
	OwnedDirs []string

	patterns []*regexp.Regexp
}

// Account returns the name that mentions the instance: its app's slug or its
// user.
func (i Instance) Account() string {
	if i.User != "" {
		return i.User
	}
	return i.Bot
}

// Login returns the login GitHub shows for what the instance does.
func (i Instance) Login() string {
	if i.User != "" {
		return i.User
	}
	return i.Bot + "[bot]"
}

// HasLogin reports whether login is the instance's. Only apps have the [bot]
// suffix, so a user named like an app doesn't count, nor the reverse.
func (i Instance) HasLogin(login string) bool {
	return strings.EqualFold(login, i.Login())
}

// Automerge says whether and how pull requests are merged once every instance
// is done. It's the same for all instances, because any of them can be the last.
type Automerge struct {
	Enabled bool
	// Method is "merge", "rebase" or "squash", or empty for the repository's
	// default.
	Method string
	// DisableLabel is the pull request label that prevents the merge, or empty.
	DisableLabel string
}

// Map is the validated installation map.
type Map struct {
	// SharedCommand is the command every instance answers to, or empty.
	SharedCommand string
	// DefaultInstance names the instance that owns every directory no other
	// instance lists.
	DefaultInstance string
	Automerge       Automerge

	instances map[string]Instance
}

// Load reads and validates the installation map at file.
func Load(file string) (*Map, error) {
	data, err := os.ReadFile(file) // nolint: gosec
	if err != nil {
		return nil, fmt.Errorf("reading installation map: %w", err)
	}
	m, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("installation map %s: %w", file, err)
	}
	return m, nil
}

// Parse validates an installation map. The error lists every problem found.
func Parse(data []byte) (*Map, error) {
	var raw rawMap
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("file is empty")
		}
		return nil, fmt.Errorf("parsing yaml: %w", err)
	}
	// A second document would otherwise be ignored without a word.
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("file must contain a single yaml document")
	}
	return raw.validate()
}

func (r rawMap) validate() (*Map, error) {
	m := &Map{
		SharedCommand:   r.SharedCommand,
		DefaultInstance: r.DefaultInstance,
		Automerge:       Automerge(r.Automerge),
		instances:       make(map[string]Instance, len(r.Instances)),
	}
	var errs []error

	if len(r.Instances) == 0 {
		errs = append(errs, errors.New("instances must list at least one instance"))
	}
	if r.SharedCommand != "" {
		if err := validateCommand(r.SharedCommand); err != nil {
			errs = append(errs, fmt.Errorf("shared_command: %w", err))
		}
	}
	if method := r.Automerge.Method; method != "" && !slices.Contains(mergeMethods, method) {
		errs = append(errs, fmt.Errorf("automerge: method %q must be one of %s", method, strings.Join(mergeMethods, ", ")))
	}
	if !r.Automerge.Enabled && (r.Automerge.Method != "" || r.Automerge.DisableLabel != "") {
		errs = append(errs, errors.New("automerge: method and disable_label need enabled: true"))
	}
	if r.DefaultInstance == "" {
		errs = append(errs, errors.New("default_instance is required"))
	} else if _, ok := r.Instances[r.DefaultInstance]; !ok {
		errs = append(errs, fmt.Errorf("default_instance %q is not in instances", r.DefaultInstance))
	}

	names := slices.Sorted(maps.Keys(r.Instances))
	for _, name := range names {
		instance, instanceErrs := r.Instances[name].validate(name, name == r.DefaultInstance)
		for _, err := range instanceErrs {
			errs = append(errs, fmt.Errorf("instance %q: %w", name, err))
		}
		m.instances[name] = instance
	}

	errs = append(errs, m.checkUnique(names)...)
	errs = append(errs, m.checkOverlaps(names)...)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return m, nil
}

func (r rawInstance) validate(name string, isDefault bool) (Instance, []error) {
	instance := Instance{
		Name:       name,
		Bot:        NormalizeBot(r.Bot),
		User:       strings.ToLower(strings.TrimSpace(r.User)),
		Command:    r.ExecutableName,
		StatusName: r.VCSStatusName,
		Address:    r.Address,
		OwnedDirs:  slices.Clone(r.OwnedDirs),
	}
	if instance.Command == "" {
		instance.Command = commandPrefix + name
	}
	if instance.StatusName == "" {
		instance.StatusName = commandPrefix + name
	}

	var errs []error
	if !nameRegex.MatchString(name) {
		errs = append(errs, errors.New("name must be lowercase letters, digits and single hyphens"))
	}
	switch {
	case r.Bot == "" && r.User == "":
		errs = append(errs, errors.New("bot is required, or user for an instance with a token"))
	case r.Bot != "" && r.User != "":
		errs = append(errs, errors.New("bot and user can't both be set: an instance has a GitHub App or a token"))
	case r.Bot != "" && !nameRegex.MatchString(instance.Bot):
		errs = append(errs, fmt.Errorf("bot %q is not a GitHub App slug", r.Bot))
	case r.User != "" && !userRegex.MatchString(instance.User):
		errs = append(errs, fmt.Errorf("user %q is not a GitHub username", r.User))
	}
	if r.ExecutableName != "" {
		if err := validateCommand(r.ExecutableName); err != nil {
			errs = append(errs, fmt.Errorf("executable_name: %w", err))
		}
	}
	if !statusNameRegex.MatchString(instance.StatusName) {
		errs = append(errs, fmt.Errorf("vcs_status_name %q must be letters, digits, dots, underscores and hyphens", instance.StatusName))
	}
	if r.Address != "" {
		if isDefault {
			errs = append(errs, errors.New("the default instance can't have an address: GitHub must be able to reach it"))
		} else if err := validateAddress(r.Address); err != nil {
			errs = append(errs, err)
		}
	}
	if len(r.OwnedDirs) == 0 && !isDefault {
		errs = append(errs, errors.New("owned_dirs is required, except for the default instance"))
	}
	for _, expr := range r.OwnedDirs {
		pattern, err := compileOwnedDir(expr)
		if err != nil {
			errs = append(errs, fmt.Errorf("owned_dirs %q: %w", expr, err))
			continue
		}
		instance.patterns = append(instance.patterns, pattern)
	}
	return instance, errs
}

func validateCommand(command string) error {
	if !nameRegex.MatchString(command) {
		return fmt.Errorf("%q must be lowercase letters, digits and single hyphens", command)
	}
	if slices.Contains(reservedCommands, command) {
		return fmt.Errorf("%q is reserved", command)
	}
	return nil
}

func validateAddress(address string) error {
	u, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("address: %w", err)
	}
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("address %q must be https://<host>[:<port>]", address)
	}
	return nil
}

// checkUnique reports instances that would answer to the same command, or act
// under the same identity or commit status name.
func (m *Map) checkUnique(names []string) []error {
	var errs []error
	for _, field := range []struct {
		name  string
		value func(Instance) string
	}{
		// Also when one is an app and the other a user: the same mention would
		// reach both.
		{"bot or user", Instance.Account},
		{"command", func(i Instance) string { return i.Command }},
		// GitHub treats status contexts that differ only by case as the same.
		{"commit status name", func(i Instance) string { return strings.ToLower(i.StatusName) }},
	} {
		usedBy := make(map[string]string)
		for _, name := range names {
			value := field.value(m.instances[name])
			if value == "" {
				continue
			}
			if other, ok := usedBy[value]; ok {
				errs = append(errs, fmt.Errorf("instances %q and %q have the same %s %q", other, name, field.name, value))
				continue
			}
			usedBy[value] = name
		}
	}
	if m.SharedCommand != "" {
		for _, name := range names {
			if m.instances[name].Command == m.SharedCommand {
				errs = append(errs, fmt.Errorf("instance %q: command %q is the shared_command", name, m.SharedCommand))
			}
		}
	}
	return errs
}

func (m *Map) checkOverlaps(names []string) []error {
	var errs []error
	for i, first := range names {
		for _, second := range names[i+1:] {
			for _, a := range m.instances[first].patterns {
				for _, b := range m.instances[second].patterns {
					if example, ok := overlap(a.String(), b.String()); ok {
						errs = append(errs, fmt.Errorf("owned_dirs of instances %q (%s) and %q (%s) overlap, for example on %q", first, a, second, b, example))
					}
				}
			}
		}
	}
	return errs
}

// Instance returns the entry called name.
func (m *Map) Instance(name string) (Instance, bool) {
	instance, ok := m.instances[name]
	return instance, ok
}

// IsCommand reports whether word invokes one instance only, by its command or
// by mentioning its account.
func (m *Map) IsCommand(word string) bool {
	for _, instance := range m.instances {
		if word == instance.Command || word == "@"+instance.Account() {
			return true
		}
	}
	return false
}

// IsInstanceLogin reports whether login is the GitHub account of an instance.
func (m *Map) IsInstanceLogin(login string) bool {
	for _, instance := range m.instances {
		if instance.HasLogin(login) {
			return true
		}
	}
	return false
}

// Instances returns every entry, sorted by name.
func (m *Map) Instances() []Instance {
	instances := make([]Instance, 0, len(m.instances))
	for _, name := range slices.Sorted(maps.Keys(m.instances)) {
		instances = append(instances, m.instances[name])
	}
	return instances
}

// Owner returns the name of the instance that owns dir, a directory relative
// to the root of the repository. Every directory inside the repository has
// exactly one owner; ok is false for anything outside it.
func (m *Map) Owner(dir string) (name string, ok bool) {
	target, ok := matchTarget(dir)
	if !ok {
		return "", false
	}
	for _, instance := range m.instances {
		for _, pattern := range instance.patterns {
			if pattern.MatchString(target) {
				return instance.Name, true
			}
		}
	}
	return m.DefaultInstance, true
}

// matchTarget returns dir as owned_dirs see it: clean, with a trailing slash,
// so that "^gcp/" covers the directory gcp itself. The root is "./".
func matchTarget(dir string) (string, bool) {
	if dir == "" || path.IsAbs(dir) {
		return "", false
	}
	dir = path.Clean(dir)
	if dir == ".." || strings.HasPrefix(dir, "../") {
		return "", false
	}
	return dir + "/", true
}

// NormalizeBot returns the app slug for a bot given as a slug or as the
// "<slug>[bot]" login GitHub shows.
func NormalizeBot(bot string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(bot)), "[bot]")
}
