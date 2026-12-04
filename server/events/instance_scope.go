// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/runatlantis/atlantis/server/core/config/raw"
	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/instance"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/logging"
)

// ErrInstanceScopeDenied reports an attempt to run a project outside the
// operator-owned directory boundary.
type ErrInstanceScopeDenied struct {
	Instance string
	Project  string
	Dir      string
}

func (e *ErrInstanceScopeDenied) Error() string {
	if e.Project != "" && e.Dir != "" {
		return fmt.Sprintf("instance %q does not own project %q in directory %q", e.Instance, e.Project, e.Dir)
	}
	if e.Project != "" {
		return fmt.Sprintf("instance %q does not own project %q", e.Instance, e.Project)
	}
	return fmt.Sprintf("instance %q does not own project directory %q", e.Instance, e.Dir)
}

// InstanceProjectSelector applies one selected installation scope to project
// configuration and final execution contexts.
type InstanceProjectSelector struct {
	Scope *instance.Scope
}

// Select returns a copy of repoCfg containing only projects owned by this
// instance. Legacy mode preserves every project.
func (s InstanceProjectSelector) Select(repoCfg valid.RepoCfg) valid.RepoCfg {
	selected := repoCfg
	selected.Projects = slices.Clone(repoCfg.Projects)
	if s.Scope == nil {
		return selected
	}
	selected.Projects = selected.Projects[:0]
	for _, project := range repoCfg.Projects {
		if s.Scope.OwnsDir(project.Dir) {
			selected.Projects = append(selected.Projects, project)
		}
	}
	return selected
}

// AuthorizeDir validates one repository-relative project directory.
func (s InstanceProjectSelector) AuthorizeDir(dir string) error {
	if s.Scope == nil || s.Scope.OwnsDir(dir) {
		return nil
	}
	return &ErrInstanceScopeDenied{Instance: s.Scope.Name, Dir: dir}
}

// FilterProjectContexts fails closed for a mixed or foreign batch. Callers
// select local projects earlier; seeing one here means a later path bypassed
// that selection and must not execute a partial batch.
func (s InstanceProjectSelector) FilterProjectContexts(contexts []command.ProjectContext) ([]command.ProjectContext, error) {
	if s.Scope == nil {
		return contexts, nil
	}
	for _, projectContext := range contexts {
		if err := s.AuthorizeDir(projectContext.RepoRelDir); err != nil {
			return nil, err
		}
	}
	return contexts, nil
}

// HasOwnedModifiedPath reports whether at least one modified repository path
// is inside this instance's directory boundary.
func (s InstanceProjectSelector) HasOwnedModifiedPath(files []string) bool {
	if s.Scope == nil {
		return len(files) > 0
	}
	for _, file := range files {
		file = strings.ReplaceAll(file, `\`, "/")
		if s.Scope.OwnsDir(path.Dir(file)) {
			return true
		}
	}
	return false
}

// HasOwnedWork resolves a command against configured projects and modified
// paths before executable hooks run. finder uses the same when_modified
// semantics as normal project selection, including supplied moduleInfo.
func (s InstanceProjectSelector) HasOwnedWork(
	log logging.SimpleLogging,
	finder ProjectFinder,
	modifiedFiles []string,
	repoCfg valid.RepoCfg,
	repoDir string,
	moduleInfo ModuleProjects,
	autodiscover bool,
	cmd *CommentCommand,
) (bool, error) {
	if s.Scope == nil {
		return true, nil
	}
	if cmd != nil && cmd.RepoRelDir != "" {
		return s.Scope.OwnsDir(cmd.RepoRelDir), nil
	}
	if cmd != nil && cmd.ProjectName != "" {
		matchingProjects := repoCfg.FindProjectsByName(cmd.ProjectName)
		for _, project := range matchingProjects {
			if s.Scope.OwnsDir(project.Dir) {
				return true, nil
			}
		}
		denied := &ErrInstanceScopeDenied{Instance: s.Scope.Name, Project: cmd.ProjectName}
		if len(matchingProjects) > 0 {
			denied.Dir = matchingProjects[0].Dir
		}
		return false, denied
	}

	ownedCfg := s.Select(repoCfg)
	if cmd != nil && cmd.DiscoverAllProjects {
		if len(ownedCfg.Projects) > 0 {
			return true, nil
		}
		ownedProject := false
		err := filepath.WalkDir(repoDir, func(filename string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.IsDir() {
				return nil
			}
			if entry.Name() == ".git" || entry.Name() == ".terraform" || entry.Name() == ".terragrunt-cache" {
				return filepath.SkipDir
			}
			rel, err := filepath.Rel(repoDir, filename)
			if err != nil {
				return err
			}
			if rel == "." || !s.Scope.OwnsDir(filepath.ToSlash(rel)) {
				return nil
			}
			isProject, err := raw.IsTerraformProjectDir(filename)
			if err != nil {
				return err
			}
			if isProject {
				ownedProject = true
				return fs.SkipAll
			}
			return nil
		})
		return ownedProject, err
	}
	if cmd != nil && cmd.Name != command.Plan && cmd.Name != command.Autoplan {
		return len(ownedCfg.Projects) > 0 || s.HasOwnedModifiedPath(modifiedFiles), nil
	}
	if len(ownedCfg.Projects) > 0 {
		matching, err := finder.DetermineProjectsViaConfig(log, modifiedFiles, ownedCfg, repoDir, moduleInfo)
		if err != nil {
			return false, err
		}
		if len(matching) > 0 {
			return true, nil
		}
	}
	if !autodiscover {
		return false, nil
	}
	if s.HasOwnedModifiedPath(modifiedFiles) {
		return true, nil
	}
	for _, file := range modifiedFiles {
		file = strings.ReplaceAll(file, `\`, "/")
		if projectDir := getProjectDir(file, repoDir); projectDir != "" {
			if s.Scope.OwnsDir(projectDir) {
				return true, nil
			}
		} else if moduleInfo != nil && slices.ContainsFunc(moduleInfo.DependentProjects(path.Dir(file)), s.Scope.OwnsDir) {
			return true, nil
		}
	}
	return false, nil
}
