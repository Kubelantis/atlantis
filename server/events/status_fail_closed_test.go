// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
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

func TestUnlock_PullStatusUnreadable(t *testing.T) {
	setup(t)
	set := rejectStatuses()
	pull := models.PullRequest{BaseRepo: testdata.GithubRepo, Num: testdata.Pull.Num, HeadCommit: "abc"}
	lock := models.ProjectLock{Pull: pull, Workspace: "default", Project: models.Project{Path: "gcp", RepoFullName: pull.BaseRepo.FullName}}
	locker := lockmocks.NewMockLocker(gomock.NewController(t))
	expectPullLocks(locker, lock)
	dlc := events.DefaultDeleteLockCommand{Locker: locker, WorkingDir: mocks.NewMockWorkingDir(), Database: brokenDB{dbUpdater.Database, true}, UnappliedStatusUpdater: commitUpdater}

	_, err := dlc.DeleteLocksByPull(logging.NewNoopLogger(t), pull.BaseRepo, pull.Num)
	Ok(t, err)
	Equals(t, []string{"apply pending"}, *set)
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
