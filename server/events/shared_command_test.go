// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-github/v88/github"
	. "github.com/petergtz/pegomock/v4"

	"github.com/runatlantis/atlantis/server/core/federation"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/models/testdata"
	vcsmocks "github.com/runatlantis/atlantis/server/events/vcs/mocks"
	"github.com/runatlantis/atlantis/server/logging"
	"github.com/runatlantis/atlantis/server/metrics/metricstest"
	. "github.com/runatlantis/atlantis/testing"
)

func federatedParser(t *testing.T, instance string, sharedCommand string) *events.CommentParser {
	t.Helper()
	content := ownershipMap
	if sharedCommand != "" {
		content += "shared_command: " + sharedCommand + "\n"
	}
	installation, err := federation.Parse([]byte(content))
	Ok(t, err)
	scope, err := federation.NewScope(installation, instance)
	Ok(t, err)
	parser := events.NewCommentParser("", "", "", "", "", scope.Instance.Command, command.AllCommentCommands, nil)
	parser.Federation = scope
	return parser
}

func TestParse_Federation(t *testing.T) {
	const ignored, own, shared = "ignored", "own", "shared"
	// Anything else is part of the expected reply.
	for _, c := range []struct {
		comment string
		// What the instances aws and default do with the comment.
		aws, def string
	}{
		{"atlantis plan", shared, shared},
		{"`Atlantis plan`", shared, shared},
		{"atlantis\tapply", shared, shared},
		{"atlantis unlock", shared, shared},
		{"atlantis plan -d aws/vpc", shared, ignored},
		{"atlantis plan -d other", ignored, shared},
		{"atlantis plan -w staging", ignored, shared},
		{"atlantis plan -d 'aws/*'", shared, shared},
		{"atlantis apply -p aws-vpc", shared, shared},
		// Only with a target that one instance owns.
		{"atlantis import -d aws/vpc addr id", shared, ignored},
		{"atlantis import -d other addr id", ignored, shared},
		{"atlantis import -p aws-vpc addr id", shared, shared},
		{"atlantis import -d 'aws/*' addr id", ignored, "Import refused"},
		{"atlantis import -w staging addr id", ignored, "Import refused"},
		{"atlantis import addr id", ignored, "such as `atlantis-default import`"},
		{"atlantis state rm -d aws/vpc addr", shared, ignored},
		{"atlantis state rm -p aws-vpc addr", shared, shared},
		{"atlantis state rm -d 'aws/*' addr", ignored, "State refused"},
		{"atlantis state rm -w staging addr", ignored, "State refused"},
		{"atlantis state rm addr", ignored, "such as `atlantis-default state rm`"},
		{"atlantis-aws plan", own, ignored},
		{"@atlantis-aws plan", own, ignored},
		{"@Atlantis-AWS apply -d other", own, ignored},
		{"atlantis-aws import addr id", own, ignored},
		{"atlantis-aws state rm addr", own, ignored},
		{"atlantis-default plan", ignored, own},
		{"atlantis-gcp plan", ignored, ignored},
		{"@atlantis-gcp plan", ignored, ignored},
		// One reply, from the default instance.
		{"atlantis", ignored, "atlantis <command>"},
		{"atlantis help", ignored, "atlantis <command>"},
		{"atlantis nope", ignored, "unknown command"},
		{"atlantis plan --nope", ignored, "unknown flag"},
		{"atlantis plan -h", ignored, "Usage of plan"},
		{"terraform plan", ignored, "instead of `terraform`"},
		{"atlants plan", ignored, "instead of `atlants`"},
		// Asked of one instance, it replies itself, under its own name.
		{"atlantis-aws help", "atlantis-aws <command>", ignored},
		{"atlantis-aws nope", "Run 'atlantis-aws --help'", ignored},
		{"run plan", ignored, ignored},
		{"@ plan", ignored, ignored},
		{"@", ignored, ignored},
		{"``", ignored, ignored},
		{"please plan", ignored, ignored},
		{"atlantis plan\nmore text", ignored, ignored},
	} {
		for instance, exp := range map[string]string{"aws": c.aws, "default": c.def} {
			t.Run(instance+": "+c.comment, func(t *testing.T) {
				result := federatedParser(t, instance, "atlantis").Parse(c.comment, models.Github)
				Equals(t, exp == ignored, result.Ignore)
				switch exp {
				case ignored:
					Assert(t, result.Command == nil && result.CommentResponse == "", "ignored comments get no answer: %+v", result)
				case own, shared:
					Assert(t, result.Command != nil, "expected a command, got %+v", result)
					Equals(t, exp == shared, result.Command.IsShared())
					Equals(t, instance == "default" || exp == own, result.Command.RepliesForAll())
				default:
					Assert(t, result.Command == nil && strings.Contains(result.CommentResponse, exp), "expected %q in %q", exp, result.CommentResponse)
				}
			})
		}
	}
}

func TestParse_FederationWithoutSharedCommand(t *testing.T) {
	parser := federatedParser(t, "default", "")
	for _, comment := range []string{"atlantis plan", "atlantis help", "terraform plan", "run plan", "@ plan", "atlantis-aws plan"} {
		Equals(t, events.CommentParseResult{Ignore: true}, parser.Parse(comment, models.Github))
	}
	Assert(t, parser.Parse("atlantis-default plan", models.Github).Command != nil, "an instance answers to its own name")
	Assert(t, parser.Parse("@atlantis-default plan", models.Github).Command != nil, "an instance answers to its app")
}

func verifyComments(vcsClient *vcsmocks.MockClient, times int) {
	vcsClient.VerifyWasCalled(Times(times)).CreateComment(
		Any[logging.SimpleLogging](), Any[models.Repo](), Any[int](), Any[string](), Any[string]())
}

func TestRunCommentCommand_SharedRefusedTarget(t *testing.T) {
	for name, c := range map[string]struct {
		unknown, isDefault bool
		comments           int
	}{
		"owned by another instance":             {false, false, 0},
		"owned by another instance, at default": {false, true, 0},
		"owned by nobody":                       {true, false, 0},
		"owned by nobody, at default":           {true, true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			vcsClient := setup(t)
			pull := &github.PullRequest{State: github.Ptr("open")}
			modelPull := models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num}
			When(githubGetter.GetPullRequest(Any[logging.SimpleLogging](), Eq(testdata.GithubRepo), Eq(testdata.Pull.Num))).ThenReturn(pull, nil)
			When(eventParsing.ParseGithubPull(Any[logging.SimpleLogging](), Eq(pull))).ThenReturn(modelPull, modelPull.BaseRepo, testdata.GithubRepo, nil)
			When(projectCommandBuilder.BuildPlanCommands(Any[*command.Context](), Any[*events.CommentCommand]())).
				ThenReturn(nil, &events.TargetRefusedError{Reason: "refused", Unknown: c.unknown})
			set := recordStatuses()

			ch.RunCommentCommand(testdata.GithubRepo, &testdata.GithubRepo, nil, testdata.User, testdata.Pull.Num,
				&events.CommentCommand{Name: command.Plan, ProjectName: "vpc", Shared: true, DefaultInstance: c.isDefault})

			verifyComments(vcsClient, c.comments)
			Equals(t, 0, len(*set))
		})
	}
}

// An instance with nothing to do for the shared command posts no comment, but
// says so when it was addressed by name.
func TestSharedCommand_NothingToDo(t *testing.T) {
	const notPlanned, plannedNothing = false, true
	for _, c := range []struct {
		name     string
		cmd      events.CommentCommand
		recorded bool
		err      error
		comments int
		statuses []string
	}{
		{"plan", events.CommentCommand{Name: command.Plan, Shared: true}, notPlanned, nil, 0, []string{"plan success", "policy_check success", "apply success"}},
		{"plan by name", events.CommentCommand{Name: command.Plan}, notPlanned, nil, 1, nil},
		{"plan error", events.CommentCommand{Name: command.Plan, Shared: true}, notPlanned, errors.New("broken"), 1, []string{"plan failed"}},
		{"apply", events.CommentCommand{Name: command.Apply, Shared: true}, plannedNothing, nil, 0, []string{"apply success"}},
		{"apply by name", events.CommentCommand{Name: command.Apply}, plannedNothing, nil, 1, []string{"apply success"}},
		{"apply error", events.CommentCommand{Name: command.Apply, Shared: true}, plannedNothing, errors.New("broken"), 1, []string{"apply failed"}},
		{"apply before any plan", events.CommentCommand{Name: command.Apply, Shared: true}, notPlanned, errors.New("no current plan status found"), 0, nil},
		{"approve_policies", events.CommentCommand{Name: command.ApprovePolicies, Shared: true}, plannedNothing, nil, 0, []string{"policy_check pending", "policy_check success"}},
		{"approve_policies before any plan", events.CommentCommand{Name: command.ApprovePolicies, Shared: true}, notPlanned, errors.New("no pull dir"), 0, nil},
		{"import", events.CommentCommand{Name: command.Import, Shared: true}, plannedNothing, nil, 0, nil},
		{"import by name", events.CommentCommand{Name: command.Import}, plannedNothing, nil, 1, nil},
		{"import error", events.CommentCommand{Name: command.Import, Shared: true}, plannedNothing, errors.New("broken"), 1, nil},
		{"state rm", events.CommentCommand{Name: command.State, SubName: "rm", Shared: true}, plannedNothing, nil, 0, nil},
		{"state rm by name", events.CommentCommand{Name: command.State, SubName: "rm"}, plannedNothing, nil, 1, nil},
		{"state rm error", events.CommentCommand{Name: command.State, SubName: "rm", Shared: true}, plannedNothing, errors.New("broken"), 1, nil},
		{"unlock", events.CommentCommand{Name: command.Unlock, Shared: true}, plannedNothing, nil, 0, nil},
		{"unlock by name", events.CommentCommand{Name: command.Unlock}, plannedNothing, nil, 1, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			vcsClient := setup(t)
			planCommandRunner.FederationMode = true
			applyCommandRunner.FederationMode = true
			approvePoliciesCommandRunner.FederationMode = true
			logger := logging.NewNoopLogger(t)
			pull := models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num, HeadCommit: "abc"}
			ctx := &command.Context{
				User: testdata.User, Log: logger, Scope: metricstest.NewLoggingScope(t, logger, "atlantis"),
				Pull: pull, HeadRepo: testdata.GithubRepo, Trigger: command.CommentTrigger,
			}
			if c.recorded {
				status, err := dbUpdater.Database.UpdatePullWithResults(pull, nil)
				Ok(t, err)
				ctx.PullStatus = &status
			}
			cmd := &c.cmd
			none := []command.ProjectContext{}
			When(projectCommandBuilder.BuildPlanCommands(ctx, cmd)).ThenReturn(none, c.err)
			When(projectCommandBuilder.BuildApplyCommands(ctx, cmd)).ThenReturn(none, c.err)
			When(projectCommandBuilder.BuildApprovePoliciesCommands(ctx, cmd)).ThenReturn(none, c.err)
			When(projectCommandBuilder.BuildImportCommands(ctx, cmd)).ThenReturn(none, c.err)
			When(projectCommandBuilder.BuildStateRmCommands(ctx, cmd)).ThenReturn(none, c.err)
			set := recordStatuses()

			map[command.Name]events.CommentCommandRunner{
				command.Plan:            planCommandRunner,
				command.Apply:           applyCommandRunner,
				command.ApprovePolicies: approvePoliciesCommandRunner,
				command.Import:          importCommandRunner,
				command.State:           events.NewStateCommandRunner(pullUpdater, dbUpdater, projectCommandBuilder, projectCommandRunner),
				command.Unlock:          unlockCommandRunner,
			}[cmd.Name].Run(ctx, cmd)

			verifyComments(vcsClient, c.comments)
			if c.name != "plan by name" {
				Equals(t, append([]string{}, c.statuses...), append([]string{}, *set...))
			}
		})
	}
}

func TestSharedUnlock_DisabledByLabel(t *testing.T) {
	for name, isDefault := range map[string]bool{"default instance": true, "other instance": false} {
		t.Run(name, func(t *testing.T) {
			vcsClient := setup(t)
			When(vcsClient.GetPullLabels(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest]())).ThenReturn([]string{"do-not-unlock"}, nil)
			ctx := &command.Context{Log: logging.NewNoopLogger(t), Pull: models.PullRequest{BaseRepo: testdata.GithubRepo, Num: 1}}
			unlockCommandRunner.Run(ctx, &events.CommentCommand{Name: command.Unlock, Shared: true, DefaultInstance: isDefault})
			if isDefault {
				verifyComments(vcsClient, 1)
			} else {
				verifyComments(vcsClient, 0)
			}
		})
	}
}

// --disable-apply-all matters only to an instance that has something to apply.
func TestSharedApply_DisableApplyAll(t *testing.T) {
	for name, c := range map[string]struct {
		results  []command.ProjectResult
		comments int
	}{
		"nothing planned": {nil, 0},
		"a plan": {[]command.ProjectResult{{Command: command.Plan, RepoRelDir: "gcp", Workspace: "default",
			ProjectCommandOutput: command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add, 0 to change, 0 to destroy."}}}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			vcsClient := setup(t)
			applyCommandRunner.DisableApplyAll = true
			pull := models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num}
			status, err := dbUpdater.Database.UpdatePullWithResults(pull, c.results)
			Ok(t, err)
			ctx := &command.Context{Log: logging.NewNoopLogger(t), Pull: pull, PullStatus: &status}
			applyCommandRunner.Run(ctx, &events.CommentCommand{Name: command.Apply, Shared: true})
			verifyComments(vcsClient, c.comments)
		})
	}
}

func TestSharedCancel(t *testing.T) {
	repo := models.Repo{FullName: "owner/repo"}
	for name, c := range map[string]struct {
		running, shared bool
		comments        int
	}{
		"running": {true, true, 1},
		"idle":    {false, true, 0},
		"by name": {false, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			RegisterMockTestingT(t)
			vcsClient := vcsmocks.NewMockClient()
			locker := events.NewDefaultWorkingDirLocker()
			tracker := events.NewCancellationTracker()
			pull := models.PullRequest{Num: 1, BaseRepo: repo}
			if c.running {
				release, err := locker.TryLockPull(repo, 1, command.Plan, events.WorkingDirLockMetadata{})
				Ok(t, err)
				defer release()
			}
			runner := events.NewCancelCommandRunner(vcsClient, &events.DefaultProjectCommandRunner{CancellationTracker: tracker, WorkingDirLocker: locker}, nil, false)
			runner.WorkingDirLocker = locker
			runner.Run(&command.Context{Log: logging.NewNoopLogger(t), Pull: pull}, &events.CommentCommand{Name: command.Cancel, Shared: c.shared})
			Assert(t, tracker.IsCancelled(pull), "cancel must work with or without a reply")
			verifyComments(vcsClient, c.comments)
		})
	}
}
