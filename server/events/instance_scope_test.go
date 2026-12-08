// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/instance"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/logging"
)

func prodScope(t *testing.T) *instance.Scope {
	t.Helper()
	path := filepath.Join(t.TempDir(), "installation.yaml")
	err := os.WriteFile(path, []byte(`
instances:
  prod:
    owned_dirs: ['^envs/prod(?:/|$)', '^shared/prod(?:/|$)']
    bot: prod-bot
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	installation, err := instance.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := installation.Select("prod")
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func project(name, dir string) valid.Project {
	return valid.Project{Name: &name, Dir: dir, Workspace: "default"}
}

func TestInstanceProjectSelectorSelectsOwnedProjectsWithoutMutatingInput(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	input := valid.RepoCfg{Projects: []valid.Project{
		project("dev", "envs/dev/app"),
		project("prod", "envs/prod/app"),
		project("shared", "shared/prod/network"),
	}}

	selected := selector.Select(input)
	if len(selected.Projects) != 2 || selected.Projects[0].GetName() != "prod" || selected.Projects[1].GetName() != "shared" {
		t.Fatalf("Select() projects = %#v", selected.Projects)
	}
	if len(input.Projects) != 3 {
		t.Fatalf("Select() mutated input: %#v", input.Projects)
	}
}

func TestInstanceProjectSelectorLegacyModeKeepsAllProjects(t *testing.T) {
	selector := events.InstanceProjectSelector{}
	input := valid.RepoCfg{Projects: []valid.Project{project("dev", "envs/dev"), project("prod", "envs/prod")}}
	if got := selector.Select(input); len(got.Projects) != 2 {
		t.Fatalf("Select() projects = %#v", got.Projects)
	}
}

func TestInstanceProjectSelectorAuthorizeDir(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	if err := selector.AuthorizeDir("envs/prod/app"); err != nil {
		t.Fatalf("AuthorizeDir() error = %v", err)
	}
	for _, dir := range []string{"envs/dev/app", "../envs/prod/app", "/envs/prod/app"} {
		err := selector.AuthorizeDir(dir)
		var denied *events.ErrInstanceScopeDenied
		if !errors.As(err, &denied) {
			t.Errorf("AuthorizeDir(%q) error = %v", dir, err)
		}
	}
}

func TestInstanceProjectSelectorFiltersFinalProjectContexts(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	contexts := []command.ProjectContext{
		{RepoRelDir: "envs/prod/app", Workspace: "default"},
		{RepoRelDir: "envs/dev/app", Workspace: "default"},
	}

	selected, err := selector.FilterProjectContexts(contexts)
	if err == nil {
		t.Fatal("FilterProjectContexts() expected a mixed-scope error")
	}
	if len(selected) != 0 {
		t.Fatalf("FilterProjectContexts() returned partial batch %#v", selected)
	}
}

func TestInstanceProjectSelectorRecognizesOwnedModifiedPaths(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	if !selector.HasOwnedModifiedPath([]string{"README.md", "envs/prod/app/main.tf"}) {
		t.Fatal("HasOwnedModifiedPath() = false for owned file")
	}
	if selector.HasOwnedModifiedPath([]string{"README.md", "envs/dev/app/main.tf", "envs/production/main.tf"}) {
		t.Fatal("HasOwnedModifiedPath() = true for foreign files")
	}
}

func TestInstanceProjectSelectorFindsOwnedConfiguredWork(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	prod := project("prod", "envs/prod/app")
	prod.Autoplan = valid.Autoplan{Enabled: true, WhenModified: []string{"../../../modules/shared/**/*.tf"}}
	dev := project("dev", "envs/dev/app")
	dev.Autoplan = valid.Autoplan{Enabled: true, WhenModified: []string{"**/*.tf"}}
	repoCfg := valid.RepoCfg{Projects: []valid.Project{dev, prod}}
	finder := &events.DefaultProjectFinder{}
	logger := logging.NewNoopLogger(t)

	owned, err := selector.HasOwnedWork(logger, finder, []string{"modules/shared/network/main.tf"}, repoCfg, "", nil, false, &events.CommentCommand{Name: command.Autoplan})
	if err != nil || !owned {
		t.Fatalf("HasOwnedWork(shared module) = %v, %v", owned, err)
	}
	owned, err = selector.HasOwnedWork(logger, finder, []string{"envs/dev/app/main.tf"}, repoCfg, "", nil, true, &events.CommentCommand{Name: command.Autoplan})
	if err != nil || owned {
		t.Fatalf("HasOwnedWork(foreign change) = %v, %v", owned, err)
	}
}

func TestInstanceProjectSelectorFindsOwnedNamedWork(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	repoCfg := valid.RepoCfg{Projects: []valid.Project{project("dev", "envs/dev/app"), project("prod", "envs/prod/app")}}

	owned, err := selector.HasOwnedWork(logging.NewNoopLogger(t), &events.DefaultProjectFinder{}, nil, repoCfg, "", nil, false, &events.CommentCommand{Name: command.Plan, ProjectName: "prod"})
	if err != nil || !owned {
		t.Fatalf("HasOwnedWork(prod) = %v, %v", owned, err)
	}
	owned, err = selector.HasOwnedWork(logging.NewNoopLogger(t), &events.DefaultProjectFinder{}, nil, repoCfg, "", nil, false, &events.CommentCommand{Name: command.Plan, ProjectName: "dev"})
	var denied *events.ErrInstanceScopeDenied
	if owned || !errors.As(err, &denied) {
		t.Fatalf("HasOwnedWork(dev) = %v, %v", owned, err)
	}
	if denied.Project != "dev" || denied.Dir != "envs/dev/app" {
		t.Fatalf("scope denial = %#v", denied)
	}
}

type instanceModuleDependents map[string][]string

func (m instanceModuleDependents) DependentProjects(dir string) []string { return m[dir] }

func TestInstanceProjectSelectorFindsOwnedAutodiscoveredModuleDependent(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	owned, err := selector.HasOwnedWork(logging.NewNoopLogger(t), &events.DefaultProjectFinder{},
		[]string{"modules/shared/main.tf"}, valid.RepoCfg{}, t.TempDir(),
		instanceModuleDependents{"modules/shared": {"envs/prod/app"}}, true,
		&events.CommentCommand{Name: command.Autoplan})
	if err != nil || !owned {
		t.Fatalf("HasOwnedWork(shared module) = %v, %v", owned, err)
	}
}

func TestInstanceProjectSelectorDiscoverAllRequiresOwnedProject(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	repoDir := t.TempDir()
	devDir := filepath.Join(repoDir, "envs", "dev", "app")
	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "main.tf"), []byte("terraform {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := &events.CommentCommand{Name: command.Plan, DiscoverAllProjects: true}
	owned, err := selector.HasOwnedWork(logging.NewNoopLogger(t), &events.DefaultProjectFinder{}, nil, valid.RepoCfg{}, repoDir, nil, true, cmd)
	if err != nil || owned {
		t.Fatalf("HasOwnedWork(foreign discovery) = %v, %v", owned, err)
	}

	prodDir := filepath.Join(repoDir, "envs", "prod", "app")
	if err := os.MkdirAll(prodDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prodDir, "main.tf"), []byte("terraform {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	owned, err = selector.HasOwnedWork(logging.NewNoopLogger(t), &events.DefaultProjectFinder{}, nil, valid.RepoCfg{}, repoDir, nil, true, cmd)
	if err != nil || !owned {
		t.Fatalf("HasOwnedWork(owned discovery) = %v, %v", owned, err)
	}
}

func TestProjectCommandBuilderRejectsForeignTargetBeforeClone(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	builder := &events.DefaultProjectCommandBuilder{InstanceSelector: selector}
	ctx := &command.Context{}

	tests := []struct {
		name string
		run  func() error
	}{
		{
			name: "plan",
			run: func() error {
				_, err := builder.BuildPlanCommands(ctx, &events.CommentCommand{Name: command.Plan, RepoRelDir: "envs/dev/app"})
				return err
			},
		},
		{
			name: "apply",
			run: func() error {
				_, err := builder.BuildApplyCommands(ctx, &events.CommentCommand{Name: command.Apply, RepoRelDir: "envs/dev/app"})
				return err
			},
		},
		{
			name: "import",
			run: func() error {
				_, err := builder.BuildImportCommands(ctx, &events.CommentCommand{Name: command.Import, RepoRelDir: "envs/dev/app"})
				return err
			},
		},
		{
			name: "state rm",
			run: func() error {
				_, err := builder.BuildStateRmCommands(ctx, &events.CommentCommand{Name: command.State, SubName: "rm", RepoRelDir: "envs/dev/app"})
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var denied *events.ErrInstanceScopeDenied
			if err := tt.run(); !errors.As(err, &denied) {
				t.Fatalf("command error = %v", err)
			}
		})
	}
}

func TestPreWorkflowHooksRejectForeignTargetBeforeClone(t *testing.T) {
	selector := events.InstanceProjectSelector{Scope: prodScope(t)}
	repo := models.Repo{FullName: "org/repo", VCSHost: models.VCSHost{Hostname: "github.com", Type: models.Github}}
	runner := events.DefaultPreWorkflowHooksCommandRunner{
		InstanceSelector: selector,
		GlobalCfg: valid.GlobalCfg{Repos: []valid.Repo{{
			ID:               repo.ID(),
			PreWorkflowHooks: []*valid.WorkflowHook{{RunCommand: "dangerous-hook"}},
		}}},
	}
	ctx := &command.Context{Pull: models.PullRequest{BaseRepo: repo}, Log: logging.NewNoopLogger(t)}

	err := runner.RunPreHooks(ctx, &events.CommentCommand{Name: command.Plan, RepoRelDir: "envs/dev/app"})
	var denied *events.ErrInstanceScopeDenied
	if !errors.As(err, &denied) {
		t.Fatalf("RunPreHooks() error = %v", err)
	}
	if ctx.CommandSkipped {
		t.Fatal("RunPreHooks() marked explicit foreign target as a silent skip")
	}
}
