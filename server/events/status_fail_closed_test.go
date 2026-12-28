// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	. "github.com/petergtz/pegomock/v4"
	"go.uber.org/mock/gomock"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/db"
	lockmocks "github.com/runatlantis/atlantis/server/core/locking/mocks"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/mocks"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/models/testdata"
	"github.com/runatlantis/atlantis/server/logging"
	"github.com/runatlantis/atlantis/server/metrics/metricstest"
	. "github.com/runatlantis/atlantis/testing"
)

// rejectStatuses is recordStatuses, except that setting the statuses in
// rejected fails. Statuses that failed are recorded with a "!".
func rejectStatuses(rejected ...string) *[]string {
	var set []string
	record := func(args []Param) ReturnValues {
		status := args[4].(command.Name).String() + " " + args[3].(models.CommitStatus).String()
		if slices.Contains(rejected, status) {
			set = append(set, "!"+status)
			return ReturnValues{errors.New("status rejected")}
		}
		set = append(set, status)
		return ReturnValues{nil}
	}
	When(commitUpdater.UpdateCombined(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Any[models.CommitStatus](), Any[command.Name]())).Then(record)
	When(commitUpdater.UpdateCombinedCount(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Any[models.CommitStatus](), Any[command.Name](), Any[models.ProjectCounts]())).Then(record)
	return &set
}

func federationContext(t *testing.T, trigger command.Trigger) *command.Context {
	logger := logging.NewNoopLogger(t)
	return &command.Context{
		User: testdata.User, Log: logger, Scope: metricstest.NewLoggingScope(t, logger, "atlantis"),
		Pull:     models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num, HeadCommit: "abc"},
		HeadRepo: testdata.GithubRepo, Trigger: trigger,
	}
}

// If an earlier status can't be replaced it may still be successful, so the
// plan status must not become successful next to it.
func TestPlan_StatusesFailClosed(t *testing.T) {
	plan := command.ProjectContext{CommandName: command.Plan, RepoRelDir: "gcp", Workspace: "default"}
	check := command.ProjectContext{CommandName: command.PolicyCheck, RepoRelDir: "gcp", Workspace: "default"}
	for name, c := range map[string]struct {
		federation bool
		rejected   string
		planned    int
		comments   int
		failed     bool
		exp        []string
	}{
		"plan":   {true, "plan pending", 0, 1, true, []string{"!plan pending", "plan failed"}},
		"apply":  {true, "apply pending", 1, 3, true, []string{"plan pending", "policy_check pending", "!apply pending", "plan failed", "policy_check pending", "policy_check success"}},
		"policy": {true, "policy_check pending", 1, 3, true, []string{"plan pending", "!policy_check pending", "apply pending", "plan failed", "!policy_check pending", "policy_check success"}},
		// Without federation mode, a token that can't set statuses can still plan.
		"plan, no federation": {false, "plan pending", 1, 2, false, []string{"!plan pending", "plan success", "policy_check pending", "policy_check success"}},
	} {
		for _, trigger := range []command.Trigger{command.AutoTrigger, command.CommentTrigger} {
			t.Run(name+map[command.Trigger]string{command.AutoTrigger: ", autoplan", command.CommentTrigger: ", comment"}[trigger], func(t *testing.T) {
				vcsClient := setup(t)
				planCommandRunner.FederationMode = c.federation
				ctx := federationContext(t, trigger)
				projects := []command.ProjectContext{plan, check}
				var cmd *events.CommentCommand
				if trigger == command.CommentTrigger {
					cmd = &events.CommentCommand{Name: command.Plan}
				}
				When(projectCommandBuilder.BuildAutoplanCommands(ctx)).ThenReturn(projects, nil)
				When(projectCommandBuilder.BuildPlanCommands(ctx, cmd)).ThenReturn(projects, nil)
				When(projectCommandRunner.Plan(plan)).ThenReturn(command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add, 0 to change, 0 to destroy."}})
				When(projectCommandRunner.PolicyCheck(check)).ThenReturn(command.ProjectCommandOutput{PolicyCheckResults: &models.PolicyCheckResults{}})
				set := rejectStatuses(c.rejected)

				planCommandRunner.Run(ctx, cmd)
				Equals(t, c.exp, *set)
				Equals(t, c.failed, ctx.CommandHasErrors)
				projectCommandRunner.VerifyWasCalled(Times(c.planned)).Plan(Any[command.ProjectContext]())
				verifyComments(vcsClient, c.comments)
			})
		}
	}
}

// Results recorded for another commit say nothing about the current one.
func TestStatuses_NotFromAnotherCommit(t *testing.T) {
	old := command.ProjectResult{Command: command.PolicyCheck, RepoRelDir: "gcp", Workspace: "default", ProjectCommandOutput: command.ProjectCommandOutput{PolicyCheckResults: &models.PolicyCheckResults{}}}
	for name, c := range map[string]struct {
		federation, silent bool
		recorded           string
		cmd                events.CommentCommand
		exp                []string
	}{
		"plan":                             {true, true, "old", events.CommentCommand{Name: command.Plan, ProjectName: "other"}, nil},
		"plan, replying":                   {true, false, "old", events.CommentCommand{Name: command.Plan, ProjectName: "other"}, nil},
		"plan, no federation":              {false, true, "old", events.CommentCommand{Name: command.Plan, ProjectName: "other"}, nil},
		"plan, nothing recorded":           {true, true, "", events.CommentCommand{Name: command.Plan, ProjectName: "other"}, nil},
		"plan, nothing recorded, replying": {true, false, "", events.CommentCommand{Name: command.Plan, ProjectName: "other"}, nil},
		"plan, same commit":                {true, true, "abc", events.CommentCommand{Name: command.Plan, ProjectName: "other"}, []string{"apply pending", "plan success"}},
		"approve_policies":                 {true, true, "old", events.CommentCommand{Name: command.ApprovePolicies}, []string{"policy_check pending"}},
		"approve_policies, no federation":  {false, true, "old", events.CommentCommand{Name: command.ApprovePolicies}, []string{"policy_check pending", "policy_check pending"}},
		"approve_policies, same commit":    {true, true, "abc", events.CommentCommand{Name: command.ApprovePolicies}, []string{"policy_check pending", "policy_check success"}},
	} {
		t.Run(name, func(t *testing.T) {
			setup(t)
			planCommandRunner.FederationMode, planCommandRunner.SilenceNoProjects = c.federation, c.silent
			approvePoliciesCommandRunner.FederationMode, approvePoliciesCommandRunner.SilenceNoProjects = c.federation, c.silent
			ctx := federationContext(t, command.CommentTrigger)
			if c.recorded != "" {
				pull := ctx.Pull
				pull.HeadCommit = c.recorded
				status, err := dbUpdater.Database.UpdatePullWithResults(pull, []command.ProjectResult{old})
				Ok(t, err)
				ctx.PullStatus = &status
			}
			When(projectCommandBuilder.BuildPlanCommands(ctx, &c.cmd)).ThenReturn([]command.ProjectContext{}, nil)
			When(projectCommandBuilder.BuildApprovePoliciesCommands(ctx, &c.cmd)).ThenReturn([]command.ProjectContext{}, nil)
			set := rejectStatuses()

			if c.cmd.Name == command.Plan {
				planCommandRunner.Run(ctx, &c.cmd)
			} else {
				approvePoliciesCommandRunner.Run(ctx, &c.cmd)
			}
			Equals(t, append([]string{}, c.exp...), append([]string{}, *set...))
		})
	}
}

// Clearing approvals must not leave an earlier successful status in place.
func TestApprovePolicies_StatusesFailClosed(t *testing.T) {
	for federationMode, approvals := range map[bool]int{true: 0, false: 1} {
		vcsClient := setup(t)
		approvePoliciesCommandRunner.FederationMode = federationMode
		ctx := federationContext(t, command.CommentTrigger)
		cmd := &events.CommentCommand{Name: command.ApprovePolicies, ClearPolicyApproval: true}
		project := command.ProjectContext{CommandName: command.ApprovePolicies, RepoRelDir: "gcp", Workspace: "default"}
		When(projectCommandBuilder.BuildApprovePoliciesCommands(ctx, cmd)).ThenReturn([]command.ProjectContext{project}, nil)
		When(projectCommandRunner.ApprovePolicies(project)).ThenReturn(command.ProjectCommandOutput{PolicyCheckResults: &models.PolicyCheckResults{}})
		rejectStatuses("policy_check pending")

		approvePoliciesCommandRunner.Run(ctx, cmd)
		projectCommandRunner.VerifyWasCalled(Times(approvals)).ApprovePolicies(Any[command.ProjectContext]())
		Equals(t, federationMode, ctx.CommandHasErrors)
		verifyComments(vcsClient, 1)
	}
}

// brokenDB can't store or, if unreadable, read pull statuses.
type brokenDB struct {
	db.Database
	unreadable bool
}

func (b brokenDB) GetPullStatus(pull models.PullRequest) (*models.PullStatus, error) {
	if b.unreadable {
		return nil, errors.New("database unreachable")
	}
	return b.Database.GetPullStatus(pull)
}

func (brokenDB) UpdatePullWithResults(models.PullRequest, []command.ProjectResult) (models.PullStatus, error) {
	return models.PullStatus{}, errors.New("database unreachable")
}

func TestApply_ResultsNotStored(t *testing.T) {
	setup(t)
	ctx := federationContext(t, command.CommentTrigger)
	planned := command.ProjectResult{Command: command.Plan, RepoRelDir: "gcp", Workspace: "default", ProjectCommandOutput: command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add, 0 to change, 0 to destroy."}}}
	_, err := dbUpdater.Database.UpdatePullWithResults(ctx.Pull, []command.ProjectResult{planned})
	Ok(t, err)
	dbUpdater.Database = brokenDB{Database: dbUpdater.Database}
	cmd := &events.CommentCommand{Name: command.Apply}
	project := command.ProjectContext{CommandName: command.Apply, RepoRelDir: "gcp", Workspace: "default"}
	When(projectCommandBuilder.BuildApplyCommands(ctx, cmd)).ThenReturn([]command.ProjectContext{project}, nil)
	When(projectCommandRunner.Apply(project)).ThenReturn(command.ProjectCommandOutput{ApplySuccess: "applied"})
	set := rejectStatuses()

	applyCommandRunner.Run(ctx, cmd)
	Equals(t, []string{"apply pending", "apply failed"}, *set)
	Assert(t, ctx.CommandHasErrors, "expected the command to fail")
}

// If the apply status can't be replaced, or another instance has merged, nothing
// may be applied.
func TestApply_StatusesFailClosed(t *testing.T) {
	for name, c := range map[string]struct {
		federation bool
		rejected   string
		client     fakeInstanceStatuses
		applies    int
		exp        []string
	}{
		"accepted":                {true, "", fakeInstanceStatuses{}, 1, []string{"apply pending", "apply success"}},
		"rejected":                {true, "apply pending", fakeInstanceStatuses{}, 0, []string{"!apply pending", "apply failed"}},
		"merged by another":       {true, "", fakeInstanceStatuses{merged: []bool{true}}, 0, []string{"apply pending", "apply failed"}},
		"merge state unreadable":  {true, "", fakeInstanceStatuses{mergedErr: errors.New("forbidden")}, 0, []string{"apply pending", "apply failed"}},
		"rejected, no federation": {false, "apply pending", fakeInstanceStatuses{}, 1, []string{"!apply pending", "apply success"}},
	} {
		t.Run(name, func(t *testing.T) {
			vcsClient := setup(t)
			applyCommandRunner.FederationMode = c.federation
			autoMerger.Instances = nil
			if c.federation {
				autoMerger.Instances = newGate(t, &c.client)
			}
			ctx := federationContext(t, command.CommentTrigger)
			_, err := dbUpdater.Database.UpdatePullWithResults(ctx.Pull, []command.ProjectResult{noChangesPlan})
			Ok(t, err)
			cmd := &events.CommentCommand{Name: command.Apply}
			project := command.ProjectContext{CommandName: command.Apply, RepoRelDir: "gcp", Workspace: "default"}
			When(projectCommandBuilder.BuildApplyCommands(ctx, cmd)).ThenReturn([]command.ProjectContext{project}, nil)
			When(projectCommandRunner.Apply(project)).ThenReturn(command.ProjectCommandOutput{ApplySuccess: "applied"})
			set := rejectStatuses(c.rejected)

			applyCommandRunner.Run(ctx, cmd)
			Equals(t, c.exp, *set)
			Equals(t, c.applies == 0, ctx.CommandHasErrors)
			projectCommandRunner.VerifyWasCalled(Times(c.applies)).Apply(Any[command.ProjectContext]())
			verifyComments(vcsClient, 1)
		})
	}
}

// noChangesPlan is a project whose apply status is successful without an apply.
var noChangesPlan = command.ProjectResult{Command: command.Plan, RepoRelDir: "gcp", Workspace: "default", ProjectCommandOutput: command.ProjectCommandOutput{
	PlanSuccess: &models.PlanSuccess{TerraformOutput: "No changes. Your infrastructure matches the configuration."},
}}

// import and state rm discard the project's plan, so a successful apply status
// must be gone before they run, and come back only if it's still true.
func TestImportAndStateRm_StatusesFailClosed(t *testing.T) {
	imported := command.ProjectCommandOutput{ImportSuccess: &models.ImportSuccess{}, StateRmSuccess: &models.StateRmSuccess{}}
	notStarted := command.ProjectCommandOutput{Error: errors.New("no such directory")}
	failed := command.ProjectCommandOutput{Error: events.StateChangeFailedErr{Err: errors.New("no such resource")}}
	for name, c := range map[string]struct {
		output   command.ProjectCommandOutput
		recorded string
		rejected string
		client   fakeInstanceStatuses
		broken   bool
		runs     int
		errored  bool
		exp      []string
	}{
		"discards the plan":       {output: imported, recorded: "abc", runs: 1, exp: []string{"apply pending", "apply pending"}},
		"fails half way":          {output: failed, recorded: "abc", runs: 1, exp: []string{"apply pending", "apply pending"}},
		"changes nothing":         {output: notStarted, recorded: "abc", runs: 1, exp: []string{"apply pending", "apply success"}},
		"rejected":                {output: imported, recorded: "abc", rejected: "apply pending", errored: true, exp: []string{"!apply pending"}},
		"merged by another":       {output: imported, recorded: "abc", client: fakeInstanceStatuses{merged: []bool{true}}, errored: true, exp: []string{"apply pending", "apply success"}},
		"not stored":              {output: imported, recorded: "abc", broken: true, runs: 1, errored: true, exp: []string{"apply pending"}},
		"nothing recorded":        {output: imported, runs: 1},
		"recorded for old commit": {output: imported, recorded: "old", runs: 1},
	} {
		for _, name2 := range []command.Name{command.Import, command.State} {
			t.Run(name+", "+name2.String(), func(t *testing.T) {
				vcsClient := setup(t)
				ctx := federationContext(t, command.CommentTrigger)
				if c.recorded != "" {
					pull := ctx.Pull
					pull.HeadCommit = c.recorded
					_, err := dbUpdater.Database.UpdatePullWithResults(pull, []command.ProjectResult{noChangesPlan})
					Ok(t, err)
				}
				if c.broken {
					dbUpdater.Database = brokenDB{Database: dbUpdater.Database}
				}
				client := c.client
				dbUpdater.ApplyStatusGuard = &events.ApplyStatusGuard{Updater: commitUpdater, Instances: newGate(t, &client), Database: dbUpdater.Database}
				cmd := &events.CommentCommand{Name: name2, SubName: "rm"}
				project := command.ProjectContext{CommandName: name2, RepoRelDir: "gcp", Workspace: "default"}
				set := rejectStatuses(c.rejected)
				var before []string
				run := func([]Param) ReturnValues { before = slices.Clone(*set); return ReturnValues{c.output} }
				When(projectCommandBuilder.BuildImportCommands(ctx, cmd)).ThenReturn([]command.ProjectContext{project}, nil)
				When(projectCommandBuilder.BuildStateRmCommands(ctx, cmd)).ThenReturn([]command.ProjectContext{project}, nil)
				When(projectCommandRunner.Import(project)).Then(run)
				When(projectCommandRunner.StateRm(project)).Then(run)

				if name2 == command.Import {
					importCommandRunner.Run(ctx, cmd)
					projectCommandRunner.VerifyWasCalled(Times(c.runs)).Import(Any[command.ProjectContext]())
				} else {
					stateCommandRunner.Run(ctx, cmd)
					projectCommandRunner.VerifyWasCalled(Times(c.runs)).StateRm(Any[command.ProjectContext]())
				}
				Equals(t, append([]string{}, c.exp...), append([]string{}, *set...))
				if c.runs > 0 && len(c.exp) > 0 {
					Equals(t, []string{"apply pending"}, before)
				}
				Equals(t, c.errored, ctx.CommandHasErrors)
				verifyComments(vcsClient, 1)
			})
		}
	}
}

// What import and state rm record decides whether the apply status can be
// successful, and whether the project can be applied, before the next plan.
func TestImportAndStateRm_RecordedStatus(t *testing.T) {
	result := func(name command.Name, output command.ProjectCommandOutput) command.ProjectResult {
		return command.ProjectResult{Command: name, RepoRelDir: "gcp", Workspace: "default", ProjectCommandOutput: output}
	}
	planned := result(command.Plan, command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{}})
	broken := command.ProjectCommandOutput{Error: errors.New("broken")}
	imported := command.ProjectCommandOutput{ImportSuccess: &models.ImportSuccess{}, StateRmSuccess: &models.StateRmSuccess{}}
	failed := command.ProjectCommandOutput{Error: fmt.Errorf("wrapped: %w", events.StateChangeFailedErr{Err: errors.New("step 2")})}
	locked := command.ProjectCommandOutput{Failure: "locked by another pull request"}
	const none = models.ProjectPlanStatus(-1)

	for name, c := range map[string]struct {
		recorded  []command.ProjectResult
		succeeded models.ProjectPlanStatus
		failed    models.ProjectPlanStatus
		refused   models.ProjectPlanStatus
	}{
		"applied":       {[]command.ProjectResult{planned, result(command.Apply, command.ProjectCommandOutput{ApplySuccess: "ok"})}, models.DiscardedPlanStatus, models.ErroredPlanStatus, models.AppliedPlanStatus},
		"no changes":    {[]command.ProjectResult{noChangesPlan}, models.DiscardedPlanStatus, models.ErroredPlanStatus, models.PlannedNoChangesPlanStatus},
		"planned":       {[]command.ProjectResult{planned}, models.DiscardedPlanStatus, models.ErroredPlanStatus, models.PlannedPlanStatus},
		"apply errored": {[]command.ProjectResult{planned, result(command.Apply, broken)}, models.DiscardedPlanStatus, models.ErroredPlanStatus, models.ErroredApplyStatus},
		"plan errored":  {[]command.ProjectResult{result(command.Plan, broken)}, models.ErroredPlanStatus, models.ErroredPlanStatus, models.ErroredPlanStatus},
		"not recorded":  {nil, none, models.ErroredPlanStatus, none},
	} {
		for output, exp := range map[*command.ProjectCommandOutput]models.ProjectPlanStatus{&imported: c.succeeded, &failed: c.failed, &locked: c.refused} {
			for _, cmdName := range []command.Name{command.Import, command.State} {
				t.Run(fmt.Sprintf("%s, %s, %v", name, cmdName, output.Error), func(t *testing.T) {
					setup(t)
					pull := federationContext(t, command.CommentTrigger).Pull
					_, err := dbUpdater.Database.UpdatePullWithResults(pull, nil)
					Ok(t, err)
					for _, r := range c.recorded {
						_, err := dbUpdater.Database.UpdatePullWithResults(pull, []command.ProjectResult{r})
						Ok(t, err)
					}
					runImportOrStateRmResult(t, pull, events.CommentCommand{Name: cmdName, SubName: "rm"},
						command.ProjectContext{CommandName: cmdName, RepoRelDir: "gcp", Workspace: "default"}, *output)

					recorded, err := dbUpdater.Database.GetPullStatus(pull)
					Ok(t, err)
					got := none
					if len(recorded.Projects) > 0 {
						got = recorded.Projects[0].Status
					}
					Equals(t, exp, got)
				})
			}
		}
	}
}

// An apply that finds nothing to do must not report success for a project that
// has to be planned again.
func TestApply_NoProjectsAfterStateChange(t *testing.T) {
	for name, c := range map[string]struct {
		after []command.ProjectResult
		exp   []string
	}{
		"unchanged": {nil, []string{"apply success"}},
		"imported":  {[]command.ProjectResult{{Command: command.Import, RepoRelDir: "gcp", Workspace: "default"}}, []string{"apply pending"}},
	} {
		t.Run(name, func(t *testing.T) {
			setup(t)
			applyCommandRunner.SilenceNoProjects = true
			ctx := federationContext(t, command.CommentTrigger)
			for _, results := range [][]command.ProjectResult{{noChangesPlan}, c.after} {
				_, err := dbUpdater.Database.UpdatePullWithResults(ctx.Pull, results)
				Ok(t, err)
			}
			cmd := &events.CommentCommand{Name: command.Apply}
			When(projectCommandBuilder.BuildApplyCommands(ctx, cmd)).ThenReturn(nil, nil)
			set := rejectStatuses()
			applyCommandRunner.Run(ctx, cmd)
			Equals(t, c.exp, *set)
		})
	}
}

// unlock and discarding a plan in the UI must not touch anything if the apply
// status can't be replaced first.
func TestUnlock_StatusesFailClosed(t *testing.T) {
	pull := models.PullRequest{BaseRepo: testdata.GithubRepo, Num: testdata.Pull.Num, HeadCommit: "abc"}
	// The lock can be from an earlier commit than the plan.
	lockPull := pull
	lockPull.HeadCommit = "old"
	lock := models.ProjectLock{Pull: lockPull, Workspace: "default", Project: models.Project{Path: "gcp", RepoFullName: pull.BaseRepo.FullName}}
	for name, c := range map[string]struct {
		rejected   string
		unreadable bool
		expErr     string
		exp        []string
		status     models.ProjectPlanStatus
	}{
		"accepted":   {"", false, "", []string{"apply pending", "apply pending"}, models.DiscardedPlanStatus},
		"rejected":   {"apply pending", false, "setting the apply status to pending: status rejected", []string{"!apply pending"}, models.PlannedNoChangesPlanStatus},
		"unreadable": {"", true, "reading the pull status: database unreachable", []string{}, models.PlannedNoChangesPlanStatus},
	} {
		for _, single := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", unlock", true: ", UI"}[single], func(t *testing.T) {
				setup(t)
				set := rejectStatuses(c.rejected)
				database := dbUpdater.Database
				_, err := database.UpdatePullWithResults(pull, []command.ProjectResult{noChangesPlan})
				Ok(t, err)
				locker := lockmocks.NewMockLocker(gomock.NewController(t))
				id := models.GenerateLockKey(lock.Project, lock.Workspace)
				if single {
					locker.EXPECT().GetLock(id).Return(&lock, nil)
				} else {
					locker.EXPECT().List().Return(map[string]models.ProjectLock{id: lock}, nil)
				}
				if c.expErr == "" {
					locker.EXPECT().UnlockExact(lock).Return(&lock, nil)
				}
				dlc := events.DefaultDeleteLockCommand{
					Locker: locker, WorkingDir: mocks.NewMockWorkingDir(), Database: database,
					ApplyStatusGuard: &events.ApplyStatusGuard{Updater: commitUpdater, Database: brokenDB{database, c.unreadable}},
				}

				if single {
					_, err = dlc.DeleteLock(logging.NewNoopLogger(t), id)
				} else {
					_, err = dlc.DeleteLocksByPull(logging.NewNoopLogger(t), pull.BaseRepo, pull.Num)
				}
				if c.expErr == "" {
					Ok(t, err)
				} else {
					ErrContains(t, c.expErr, err)
				}
				Equals(t, c.exp, append([]string{}, *set...))
				recorded, err := database.GetPullStatus(pull)
				Ok(t, err)
				Equals(t, c.status, recorded.Projects[0].Status)
			})
		}
	}
}

func TestPublishRecordedPolicyStatus_AnotherCommit(t *testing.T) {
	setup(t)
	set := rejectStatuses()
	ctx := federationContext(t, command.CommentTrigger)
	pull := ctx.Pull
	pull.HeadCommit = "old"
	_, err := dbUpdater.Database.UpdatePullWithResults(pull, nil)
	Ok(t, err)
	events.PublishRecordedPolicyStatus(ctx, commitUpdater, dbUpdater.Database, valid.PolicySets{})
	Equals(t, []string{"policy_check pending"}, *set)
}
