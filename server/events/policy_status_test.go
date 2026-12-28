// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"testing"

	. "github.com/petergtz/pegomock/v4"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/models/testdata"
	"github.com/runatlantis/atlantis/server/logging"
	"github.com/runatlantis/atlantis/server/metrics/metricstest"
	. "github.com/runatlantis/atlantis/testing"
)

// A command for one project must not hide that another one failed its policies.
func TestCombinedPolicyStatus_KeepsEarlierFailures(t *testing.T) {
	const a, b = "a", "b"
	policySets := valid.PolicySets{PolicySets: []valid.PolicySet{{Name: "policy", ApproveCount: 1}}}
	policy := func(passed bool, approvals ...models.PolicySetApproval) *models.PolicyCheckResults {
		return &models.PolicyCheckResults{PolicySetResults: []models.PolicySetResult{
			{PolicySetName: "policy", Passed: passed, Hashes: []string{"h"}, Approvals: approvals},
		}}
	}
	result := func(name command.Name, dir string, output command.ProjectCommandOutput) command.ProjectResult {
		return command.ProjectResult{Command: name, RepoRelDir: dir, Workspace: "default", ProjectCommandOutput: output, PolicyCheckRequired: name == command.Plan}
	}
	planned := command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add, 0 to change, 0 to destroy."}}
	passed := command.ProjectCommandOutput{PolicyCheckResults: policy(true)}
	failed := command.ProjectCommandOutput{PolicyCheckResults: policy(false), Failure: "policies failed"}
	crashed := command.ProjectCommandOutput{Error: errors.New("conftest crashed")}
	approved := command.ProjectCommandOutput{PolicyCheckResults: policy(false, models.PolicySetApproval{Approver: "owner", Hashes: []string{"h"}})}
	refused := command.ProjectCommandOutput{Failure: "all policies must pass"}

	for name, c := range map[string]struct {
		// What's recorded for the projects before the policies of a pass.
		recorded []command.ProjectResult
		// Whether a's policies are checked, or nothing is.
		checkA bool
		status models.CommitStatus
		counts models.ProjectCounts
	}{
		"other failed, nothing checked": {
			[]command.ProjectResult{result(command.PolicyCheck, b, failed)}, false,
			models.FailedCommitStatus, models.ProjectCounts{Total: 1, Errored: 1},
		},
		"other failed": {
			[]command.ProjectResult{result(command.PolicyCheck, b, failed)}, true,
			models.FailedCommitStatus, models.ProjectCounts{Success: 1, Total: 2, Errored: 1},
		},
		"other failed, then planned without a check": {
			[]command.ProjectResult{result(command.PolicyCheck, b, failed), result(command.Plan, b, planned)}, true,
			models.PendingCommitStatus, models.ProjectCounts{Success: 1, Total: 2},
		},
		"other passed, then planned without a check": {
			[]command.ProjectResult{result(command.PolicyCheck, b, passed), result(command.Plan, b, planned)}, true,
			models.PendingCommitStatus, models.ProjectCounts{Success: 1, Total: 2},
		},
		"other planned without a check, nothing checked": {
			[]command.ProjectResult{result(command.Plan, b, planned)}, false,
			models.PendingCommitStatus, models.ProjectCounts{Total: 1},
		},
		"other crashed, then its plan was discarded": {
			[]command.ProjectResult{result(command.PolicyCheck, b, crashed), result(command.Import, b, command.ProjectCommandOutput{ImportSuccess: &models.ImportSuccess{}})}, true,
			models.FailedCommitStatus, models.ProjectCounts{Success: 1, Total: 2, Errored: 1},
		},
		"other failed, then its apply was refused": {
			[]command.ProjectResult{result(command.PolicyCheck, b, failed), result(command.Apply, b, refused)}, true,
			models.FailedCommitStatus, models.ProjectCounts{Success: 1, Total: 2, Errored: 1},
		},
		"other crashed, then its apply was refused": {
			[]command.ProjectResult{result(command.PolicyCheck, b, crashed), result(command.Apply, b, refused)}, true,
			models.FailedCommitStatus, models.ProjectCounts{Success: 1, Total: 2, Errored: 1},
		},
		"other approved": {
			[]command.ProjectResult{result(command.PolicyCheck, b, failed), result(command.ApprovePolicies, b, approved)}, true,
			models.SuccessCommitStatus, models.ProjectCounts{Success: 2, Total: 2},
		},
		"other approved, then its apply failed": {
			[]command.ProjectResult{result(command.ApprovePolicies, b, approved), result(command.Apply, b, crashed)}, true,
			models.SuccessCommitStatus, models.ProjectCounts{Success: 2, Total: 2},
		},
		"other passed, nothing checked": {
			[]command.ProjectResult{result(command.PolicyCheck, b, passed)}, false,
			models.SuccessCommitStatus, models.ProjectCounts{Success: 1, Total: 1},
		},
		"no policies, nothing checked": {
			[]command.ProjectResult{{Command: command.Plan, RepoRelDir: b, Workspace: "default", ProjectCommandOutput: planned}}, false,
			models.SuccessCommitStatus, models.ProjectCounts{},
		},
		"nothing recorded, nothing checked": {nil, false, models.SuccessCommitStatus, models.ProjectCounts{}},
	} {
		t.Run(name, func(t *testing.T) {
			setup(t)
			policyCheckCommandRunner.PolicySets = policySets
			approvePoliciesCommandRunner.PolicySets = policySets
			logger := logging.NewNoopLogger(t)
			pull := models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num, HeadCommit: "abc"}
			ctx := &command.Context{User: testdata.User, Log: logger, Scope: metricstest.NewLoggingScope(t, logger, "atlantis"), Pull: pull, HeadRepo: testdata.GithubRepo}
			for _, r := range c.recorded {
				_, err := dbUpdater.Database.UpdatePullWithResults(pull, []command.ProjectResult{r})
				Ok(t, err)
			}
			verify := func(times int) {
				t.Helper()
				commitUpdater.VerifyWasCalled(Times(times)).UpdateCombinedCount(
					Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Eq(c.status), Eq(command.PolicyCheck), Eq(c.counts))
			}

			if c.checkA {
				When(projectCommandRunner.PolicyCheck(Any[command.ProjectContext]())).ThenReturn(passed)
				policyCheckCommandRunner.Run(ctx, []command.ProjectContext{{CommandName: command.PolicyCheck, RepoRelDir: a, Workspace: "default", Log: logger, Pull: pull}})
				verify(1)
				return
			}
			policyCheckCommandRunner.Run(ctx, nil)
			verify(1)

			cmd := &events.CommentCommand{Name: command.ApprovePolicies}
			When(projectCommandBuilder.BuildApprovePoliciesCommands(ctx, cmd)).ThenReturn([]command.ProjectContext{}, nil)
			approvePoliciesCommandRunner.SilenceNoProjects = true
			approvePoliciesCommandRunner.Run(ctx, cmd)
			verify(2)
		})
	}
}

type brokenPullStatus struct{}

func (brokenPullStatus) GetPullStatus(models.PullRequest) (*models.PullStatus, error) {
	return nil, errors.New("database unreachable")
}

func TestPublishRecordedPolicyStatus(t *testing.T) {
	setup(t)
	ctx := &command.Context{Log: logging.NewNoopLogger(t), Pull: models.PullRequest{Num: 1, HeadCommit: "new"}}
	set := recordStatuses()

	// Not knowing whether policies failed isn't success.
	events.PublishRecordedPolicyStatus(ctx, commitUpdater, brokenPullStatus{}, valid.PolicySets{})
	Equals(t, []string{"policy_check failed"}, *set)
}

// If one project fails to plan, the policies of the others aren't checked
// either. Fixing only that one must not make them look checked.
func TestPolicyStatus_NeverChecked(t *testing.T) {
	setup(t)
	logger := logging.NewNoopLogger(t)
	ctx := &command.Context{
		User: testdata.User, Log: logger, Scope: metricstest.NewLoggingScope(t, logger, "atlantis"),
		Pull:     models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num, HeadCommit: "abc"},
		HeadRepo: testdata.GithubRepo, Trigger: command.CommentTrigger,
	}
	project := func(name command.Name, dir string) command.ProjectContext {
		return command.ProjectContext{CommandName: name, RepoRelDir: dir, Workspace: "default", PolicyCheckRequired: name == command.Plan}
	}
	planned := command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add, 0 to change, 0 to destroy."}}
	When(projectCommandRunner.PolicyCheck(Any[command.ProjectContext]())).ThenReturn(command.ProjectCommandOutput{PolicyCheckResults: &models.PolicyCheckResults{}})
	allowed := true
	run := func(cmd *events.CommentCommand, planB command.ProjectCommandOutput, dirs ...string) string {
		var projects []command.ProjectContext
		for _, dir := range dirs {
			projects = append(projects, project(command.Plan, dir))
			if allowed {
				projects = append(projects, project(command.PolicyCheck, dir))
			}
		}
		When(projectCommandBuilder.BuildPlanCommands(ctx, cmd)).ThenReturn(projects, nil)
		When(projectCommandRunner.Plan(project(command.Plan, "a"))).ThenReturn(planned)
		When(projectCommandRunner.Plan(project(command.Plan, "b"))).ThenReturn(planB)
		set := recordStatuses()
		planCommandRunner.Run(ctx, cmd)
		return (*set)[len(*set)-1]
	}
	states := func() []models.PolicyCheckState {
		status, err := dbUpdater.Database.GetPullStatus(ctx.Pull)
		Ok(t, err)
		return []models.PolicyCheckState{status.Projects[0].PolicyCheck, status.Projects[1].PolicyCheck}
	}

	Equals(t, "plan failed", run(&events.CommentCommand{Name: command.Plan}, command.ProjectCommandOutput{Error: errors.New("plan failed")}, "a", "b"))
	Equals(t, []models.PolicyCheckState{models.PolicyCheckPending, ""}, states())
	Equals(t, "policy_check pending", run(&events.CommentCommand{Name: command.Plan, RepoRelDir: "b"}, planned, "b"))
	Equals(t, []models.PolicyCheckState{models.PolicyCheckPending, models.PolicyCheckPassed}, states())
	Equals(t, "policy_check success", run(&events.CommentCommand{Name: command.Plan, RepoRelDir: "a"}, planned, "a"))
	Equals(t, []models.PolicyCheckState{models.PolicyCheckPassed, models.PolicyCheckPassed}, states())

	// The check is dropped if the user isn't allowed to run it. The earlier
	// pass doesn't count for the new plan.
	allowed = false
	planCommandRunner.FederationMode = true
	Equals(t, "policy_check pending", run(&events.CommentCommand{Name: command.Plan, RepoRelDir: "a"}, planned, "a"))
	Equals(t, []models.PolicyCheckState{models.PolicyCheckPending, models.PolicyCheckPassed}, states())
}
