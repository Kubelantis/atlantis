// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-github/v88/github"
	. "github.com/petergtz/pegomock/v4"

	"github.com/runatlantis/atlantis/server/core/config"
	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/federation"
	"github.com/runatlantis/atlantis/server/core/planstore"
	tfclientmocks "github.com/runatlantis/atlantis/server/core/terraform/tfclient/mocks"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/mocks"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/models/testdata"
	vcsmocks "github.com/runatlantis/atlantis/server/events/vcs/mocks"
	"github.com/runatlantis/atlantis/server/logging"
	"github.com/runatlantis/atlantis/server/metrics/metricstest"
	. "github.com/runatlantis/atlantis/testing"
)

const ownershipMap = `
default_instance: default
instances:
  aws: { owned_dirs: ['^aws/'], bot: atlantis-aws }
  gcp: { owned_dirs: ['^gcp/'], bot: atlantis-gcp }
  default: { bot: atlantis-default }
`

const ownershipRepoCfg = `
version: 3
projects:
- { name: aws-vpc, dir: aws/vpc }
- { name: gcp-vpc, dir: gcp/vpc }
- { name: other, dir: other }
`

type ownershipBuilder struct {
	*events.DefaultProjectCommandBuilder
	ctx     *command.Context
	repoDir string
	pullDir string
}

// newOwnershipBuilder returns the builder of instance, or of a server outside
// federation mode if instance is empty. The pull request changes a file in
// aws/vpc, gcp/vpc and other.
func newOwnershipBuilder(t *testing.T, instance string, repoCfg string) ownershipBuilder {
	t.Helper()
	RegisterMockTestingT(t)
	logger := logging.NewNoopLogger(t)
	scope := metricstest.NewLoggingScope(t, logger, "atlantis")

	tf := map[string]any{"main.tf": nil}
	repo := map[string]any{
		"aws":   map[string]any{"vpc": tf},
		"gcp":   map[string]any{"vpc": tf},
		"other": tf,
	}
	pullDir := DirStructure(t, map[string]any{"default": repo})
	repoDir := filepath.Join(pullDir, "default")
	if repoCfg != "" {
		Ok(t, os.WriteFile(filepath.Join(repoDir, valid.DefaultAtlantisFile), []byte(repoCfg), 0o600))
	}

	workingDir := mocks.NewMockWorkingDir()
	When(workingDir.Clone(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Any[string]())).ThenReturn(repoDir, nil)
	When(workingDir.GetWorkingDir(Any[models.Repo](), Any[models.PullRequest](), Any[string]())).ThenReturn(repoDir, nil)
	When(workingDir.GetPullDir(Any[models.Repo](), Any[models.PullRequest]())).ThenReturn(pullDir, nil)
	vcsClient := vcsmocks.NewMockClient()
	When(vcsClient.GetModifiedFiles(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest]())).
		ThenReturn([]string{"aws/vpc/main.tf", "gcp/vpc/main.tf", "other/main.tf"}, nil)

	builder := events.NewProjectCommandBuilder(
		false,
		&config.ParserValidator{},
		&events.DefaultProjectFinder{},
		vcsClient,
		workingDir,
		events.NewDefaultWorkingDirLocker(),
		valid.NewGlobalCfgFromArgs(valid.GlobalCfgArgs{AllowAllRepoSettings: true}),
		&events.DefaultPendingPlanFinder{},
		&events.CommentParser{ExecutableName: "atlantis"},
		false, false, false, false, false,
		"",
		defaultUserConfig.AutoplanFileList,
		false,
		"",
		false, false,
		"auto",
		scope,
		tfclientmocks.NewMockClient(),
		&planstore.LocalPlanStore{},
	)
	if instance != "" {
		installation, err := federation.Parse([]byte(ownershipMap))
		Ok(t, err)
		builder.Federation, err = federation.NewScope(installation, instance)
		Ok(t, err)
	}
	return ownershipBuilder{
		DefaultProjectCommandBuilder: builder,
		ctx:                          &command.Context{Log: logger, Scope: scope, Pull: models.PullRequest{HeadCommit: "abc123"}},
		repoDir:                      repoDir,
		pullDir:                      pullDir,
	}
}

func projectDirs(ctxs []command.ProjectContext) []string {
	dirs := []string{}
	for _, c := range ctxs {
		dirs = append(dirs, c.RepoRelDir)
	}
	slices.Sort(dirs)
	return dirs
}

// Every project is planned by exactly one instance, however projects are found.
func TestOwnership_GenericCommands(t *testing.T) {
	expected := map[string][]string{
		"":        {"aws/vpc", "gcp/vpc", "other"},
		"aws":     {"aws/vpc"},
		"gcp":     {"gcp/vpc"},
		"default": {"other"},
	}
	repoCfgs := map[string]string{
		"discovered": "",
		"configured": ownershipRepoCfg,
		// gcp/vpc is configured and the others are discovered.
		"both": "version: 3\nautodiscover: { mode: enabled }\nprojects:\n- { dir: gcp/vpc }\n",
	}
	for cfgName, repoCfg := range repoCfgs {
		for instance, dirs := range expected {
			t.Run(cfgName+"/"+instance, func(t *testing.T) {
				b := newOwnershipBuilder(t, instance, repoCfg)
				ctxs, err := b.BuildAutoplanCommands(b.ctx)
				Ok(t, err)
				Equals(t, dirs, projectDirs(ctxs))

				ctxs, err = b.BuildPlanCommands(b.ctx, &events.CommentCommand{Name: command.Plan})
				Ok(t, err)
				Equals(t, dirs, projectDirs(ctxs))

				ctxs, err = b.BuildPlanCommands(b.ctx, &events.CommentCommand{Name: command.Plan, DiscoverAllProjects: true})
				Ok(t, err)
				Equals(t, dirs, projectDirs(ctxs))

				ctxs, err = b.BuildImportCommands(b.ctx, &events.CommentCommand{Name: command.Import})
				Ok(t, err)
				Equals(t, dirs, projectDirs(ctxs))
			})
		}
	}
}

// An instance that owns none of the configured projects must not fall back to
// discovering projects, which "auto" does for repos that configure none.
func TestOwnership_OwnsNoConfiguredProject(t *testing.T) {
	b := newOwnershipBuilder(t, "aws", "version: 3\nprojects:\n- { dir: gcp/vpc }\n")
	ctxs, err := b.BuildAutoplanCommands(b.ctx)
	Ok(t, err)
	Equals(t, []string{}, projectDirs(ctxs))
}

func TestOwnership_TargetedCommands(t *testing.T) {
	cases := map[string]struct {
		instance   string
		target     events.CommentCommand
		regexp     bool
		restricted bool
		dirs       []string
		refusal    string
	}{
		"own dir":                      {instance: "gcp", target: events.CommentCommand{RepoRelDir: "gcp/vpc"}, dirs: []string{"gcp/vpc"}},
		"other dir":                    {instance: "gcp", target: events.CommentCommand{RepoRelDir: "aws/vpc"}, refusal: `dir "aws/vpc" belongs to instance "aws", not to "gcp"`},
		"unlisted dir":                 {instance: "gcp", target: events.CommentCommand{RepoRelDir: "new"}, refusal: `dir "new" belongs to instance "default", not to "gcp"`},
		"unlisted dir, default":        {instance: "default", target: events.CommentCommand{RepoRelDir: "new"}, dirs: []string{"new"}},
		"other dir, default":           {instance: "default", target: events.CommentCommand{RepoRelDir: "gcp/vpc"}, refusal: `belongs to instance "gcp"`},
		"outside the repo":             {instance: "default", target: events.CommentCommand{RepoRelDir: "../gcp"}, refusal: "is not in the repository"},
		"workspace means root":         {instance: "gcp", target: events.CommentCommand{Workspace: "default"}, refusal: `dir "." belongs to instance "default"`},
		"own project":                  {instance: "gcp", target: events.CommentCommand{ProjectName: "gcp-vpc"}, dirs: []string{"gcp/vpc"}},
		"other project":                {instance: "gcp", target: events.CommentCommand{ProjectName: "aws-vpc"}, refusal: `dir "aws/vpc" belongs to instance "aws"`},
		"unknown project":              {instance: "default", target: events.CommentCommand{ProjectName: "vpc-prd"}, refusal: `instance not found: no instance owns a project named "vpc-prd"`},
		"regexp":                       {instance: "gcp", regexp: true, target: events.CommentCommand{ProjectName: ".*-vpc"}, dirs: []string{"gcp/vpc"}},
		"regexp for others":            {instance: "default", regexp: true, target: events.CommentCommand{ProjectName: ".*-vpc"}, refusal: "belongs to instance"},
		"dir pattern":                  {instance: "gcp", target: events.CommentCommand{RepoRelDir: "*/vpc"}, dirs: []string{"gcp/vpc"}},
		"dir pattern for others":       {instance: "default", target: events.CommentCommand{RepoRelDir: "*/vpc"}, refusal: "belongs to instance"},
		"restricted, other project":    {instance: "gcp", restricted: true, target: events.CommentCommand{ProjectName: "aws-vpc"}, refusal: `belongs to instance "aws"`},
		"restricted, unknown":          {instance: "gcp", restricted: true, target: events.CommentCommand{ProjectName: "vpc-prd"}, refusal: "instance not found"},
		"no federation, any dir":       {target: events.CommentCommand{RepoRelDir: "aws/vpc"}, dirs: []string{"aws/vpc"}},
		"no federation, regexp":        {regexp: true, target: events.CommentCommand{ProjectName: ".*-vpc"}, dirs: []string{"aws/vpc", "gcp/vpc"}},
		"no federation, dir pattern":   {target: events.CommentCommand{RepoRelDir: "*/vpc"}, dirs: []string{"aws/vpc", "gcp/vpc"}},
		"no federation, repo root dir": {target: events.CommentCommand{RepoRelDir: "."}, dirs: []string{"."}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if c.target.RepoRelDir != "" {
				c.target.Workspace = "default"
			}
			type build func(*command.Context, *events.CommentCommand) ([]command.ProjectContext, error)
			b := newOwnershipBuilder(t, c.instance, ownershipRepoCfg)
			b.EnableRegExpCmd = c.regexp
			b.RestrictFileList = c.restricted
			for cmdName, build := range map[command.Name]build{
				command.Plan:            b.BuildPlanCommands,
				command.Apply:           b.BuildApplyCommands,
				command.Import:          b.BuildImportCommands,
				command.State:           b.BuildStateRmCommands,
				command.ApprovePolicies: b.BuildApprovePoliciesCommands,
				command.Version:         b.BuildVersionCommands,
			} {
				cmd := c.target
				cmd.Name = cmdName
				ctxs, err := build(b.ctx, &cmd)
				if c.refusal == "" {
					Ok(t, err)
					Equals(t, c.dirs, projectDirs(ctxs))
					continue
				}
				var refused *events.TargetRefusedError
				Assert(t, errors.As(err, &refused), "%s: expected a refusal, got %v", cmdName, err)
				Assert(t, strings.Contains(refused.Reason, c.refusal), "%s: expected %q, got %q", cmdName, c.refusal, refused.Reason)
				Equals(t, 0, len(ctxs))
			}
		})
	}
}

// The errors for unknown project names stay as they are outside federation mode.
func TestOwnership_UnknownProjectWithoutFederation(t *testing.T) {
	b := newOwnershipBuilder(t, "", ownershipRepoCfg)
	_, err := b.BuildPlanCommands(b.ctx, &events.CommentCommand{Name: command.Plan, ProjectName: "vpc-prd"})
	ErrEquals(t, "no project with name 'vpc-prd' is defined in 'atlantis.yaml'", err)

	b = newOwnershipBuilder(t, "", "")
	_, err = b.BuildPlanCommands(b.ctx, &events.CommentCommand{Name: command.Plan, ProjectName: "vpc-prd"})
	ErrEquals(t, "cannot specify a project name unless an atlantis.yaml file exists to configure projects", err)
}

// A plan made before its directory went to another instance is never applied.
func TestOwnership_ApplyRefusesPlansOfOthers(t *testing.T) {
	for instance, expErr := range map[string]string{
		"":    "",
		"aws": "",
		"gcp": "found a plan this instance can't use: dir \"aws/vpc\" belongs to instance \"aws\", not to \"gcp\"; comment `atlantis-gcp unlock` to discard this instance's plans, then plan again",
	} {
		t.Run(instance, func(t *testing.T) {
			b := newOwnershipBuilder(t, instance, "")
			runCmd(t, b.repoDir, "git", "init")
			Ok(t, os.WriteFile(filepath.Join(b.repoDir, "aws/vpc/default.tfplan"), nil, 0o600))
			b.ctx.PullStatus = &models.PullStatus{
				Pull:     b.ctx.Pull,
				Projects: []models.ProjectStatus{{RepoRelDir: "aws/vpc", Workspace: "default", Status: models.PlannedPlanStatus}},
			}
			ctxs, err := b.BuildApplyCommands(b.ctx, &events.CommentCommand{Name: command.Apply})
			if expErr != "" {
				ErrEquals(t, expErr, err)
				return
			}
			Ok(t, err)
			Equals(t, []string{"aws/vpc"}, projectDirs(ctxs))
		})
	}
}

// A refused command gets one reply and changes no commit status.
func TestRunCommentCommand_RefusedTarget(t *testing.T) {
	refusal := &events.TargetRefusedError{Reason: `dir "aws/vpc" belongs to instance "aws", not to "gcp"`}
	for _, name := range []command.Name{command.Plan, command.Apply, command.Import, command.Version, command.State, command.ApprovePolicies} {
		t.Run(name.String(), func(t *testing.T) {
			vcsClient := setup(t)
			pull := &github.PullRequest{State: github.Ptr("open")}
			modelPull := models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num}
			When(githubGetter.GetPullRequest(Any[logging.SimpleLogging](), Eq(testdata.GithubRepo), Eq(testdata.Pull.Num))).ThenReturn(pull, nil)
			When(eventParsing.ParseGithubPull(Any[logging.SimpleLogging](), Eq(pull))).ThenReturn(modelPull, modelPull.BaseRepo, testdata.GithubRepo, nil)
			anyCtx, anyCmd := func() *command.Context { return Any[*command.Context]() }, func() *events.CommentCommand { return Any[*events.CommentCommand]() }
			When(projectCommandBuilder.BuildPlanCommands(anyCtx(), anyCmd())).ThenReturn(nil, refusal)
			When(projectCommandBuilder.BuildApplyCommands(anyCtx(), anyCmd())).ThenReturn(nil, refusal)
			When(projectCommandBuilder.BuildImportCommands(anyCtx(), anyCmd())).ThenReturn(nil, refusal)
			When(projectCommandBuilder.BuildVersionCommands(anyCtx(), anyCmd())).ThenReturn(nil, refusal)
			When(projectCommandBuilder.BuildStateRmCommands(anyCtx(), anyCmd())).ThenReturn(nil, refusal)
			When(projectCommandBuilder.BuildApprovePoliciesCommands(anyCtx(), anyCmd())).ThenReturn(nil, refusal)

			cmd := &events.CommentCommand{Name: name, RepoRelDir: "aws/vpc", Workspace: "default"}
			if name == command.State {
				cmd.SubName = "rm"
			}
			ch.RunCommentCommand(testdata.GithubRepo, &testdata.GithubRepo, nil, testdata.User, testdata.Pull.Num, cmd)

			_, _, _, comment, _ := vcsClient.VerifyWasCalledOnce().CreateComment(
				Any[logging.SimpleLogging](), Any[models.Repo](), Any[int](), Any[string](), Any[string]()).GetCapturedArguments()
			Equals(t, "**"+name.TitleString()+" refused**: "+refusal.Reason, comment)
			commitUpdater.VerifyWasCalled(Never()).UpdateCombined(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Any[models.CommitStatus](), Any[command.Name]())
			commitUpdater.VerifyWasCalled(Never()).UpdateCombinedCount(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Any[models.CommitStatus](), Any[command.Name](), Any[models.ProjectCounts]())
		})
	}
}

// A shared import or state rm never runs in more than one instance.
func TestOwnership_SharedStateCommandsMatchOneProject(t *testing.T) {
	for _, c := range []struct {
		project string
		owner   string
	}{
		{"aws-vpc", "aws"},
		{"gcp-vpc", "gcp"},
		{".*-vpc", ""},
	} {
		for _, instance := range []string{"aws", "gcp", "default"} {
			t.Run(instance+": "+c.project, func(t *testing.T) {
				b := newOwnershipBuilder(t, instance, ownershipRepoCfg)
				b.EnableRegExpCmd = true
				for name, build := range map[command.Name]func(*command.Context, *events.CommentCommand) ([]command.ProjectContext, error){
					command.Import: b.BuildImportCommands,
					command.State:  b.BuildStateRmCommands,
				} {
					ctxs, err := build(b.ctx, &events.CommentCommand{Name: name, ProjectName: c.project, Shared: true})
					if instance == c.owner {
						Ok(t, err)
						Equals(t, []string{instance + "/vpc"}, projectDirs(ctxs))
						continue
					}
					var refused *events.TargetRefusedError
					Assert(t, errors.As(err, &refused), "%s: expected a refusal, got %v", name, err)
					Equals(t, c.owner == "", refused.Unknown)
					Equals(t, 0, len(ctxs))
				}
			})
		}
	}
}

// A pull request can't change whether an instance automerges.
func TestFederation_AutomergeIgnoresRepoConfig(t *testing.T) {
	for _, c := range []struct {
		instance    string
		server, exp bool
		repoSetting string
	}{
		{"gcp", true, true, "false"},
		{"gcp", false, false, "true"},
		{"gcp", true, true, ""},
		{"", true, false, "false"},
		{"", false, true, "true"},
	} {
		t.Run(fmt.Sprintf("%q %t %q", c.instance, c.server, c.repoSetting), func(t *testing.T) {
			repoCfg := ownershipRepoCfg
			if c.repoSetting != "" {
				repoCfg += "automerge: " + c.repoSetting + "\n"
			}
			b := newOwnershipBuilder(t, c.instance, repoCfg)
			b.EnableAutoMerge = c.server
			autoplans, err := b.BuildAutoplanCommands(b.ctx)
			Ok(t, err)
			applies, err := b.BuildApplyCommands(b.ctx, &events.CommentCommand{Name: command.Apply, ProjectName: "gcp-vpc"})
			Ok(t, err)
			Assert(t, len(autoplans) > 0 && len(applies) == 1, "expected projects, got %d and %d", len(autoplans), len(applies))
			for _, project := range append(autoplans, applies...) {
				Equals(t, c.exp, project.AutomergeEnabled)
			}
		})
	}
}
