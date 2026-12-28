// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	. "github.com/petergtz/pegomock/v4"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/mocks"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/models/testdata"
	"github.com/runatlantis/atlantis/server/logging"
	. "github.com/runatlantis/atlantis/testing"
)

func policyRunner(t *testing.T) (*events.DefaultProjectCommandRunner, *mocks.MockStepRunner) {
	RegisterMockTestingT(t)
	check := mocks.NewMockStepRunner()
	workingDir, locker := mocks.NewMockWorkingDir(), mocks.NewMockProjectLocker()
	When(workingDir.GetWorkingDir(Any[models.Repo](), Any[models.PullRequest](), Any[string]())).ThenReturn(t.TempDir(), nil)
	When(workingDir.GitReadLock(Any[models.Repo](), Any[models.PullRequest](), Any[string]())).ThenReturn(func() {})
	When(locker.TryLock(Any[logging.SimpleLogging](), Any[models.PullRequest](), Any[models.User](), Any[string](), Any[models.Project](), AnyBool())).
		ThenReturn(&events.TryLockResponse{LockAcquired: true, LockKey: "lock-key"}, nil)
	return &events.DefaultProjectCommandRunner{
		Locker: locker, LockURLGenerator: mockURLGenerator{}, PolicyCheckStepRunner: check,
		WorkingDir: workingDir, WorkingDirLocker: events.NewDefaultWorkingDirLocker(),
	}, check
}

func policyContext(t *testing.T, policySets ...string) command.ProjectContext {
	ctx := command.ProjectContext{
		Log: logging.NewNoopLogger(t), User: testdata.User, Workspace: "default", RepoRelDir: ".", PolicyCheckRequired: true,
		Steps: []valid.Step{{StepName: "policy_check"}},
	}
	ctx.PolicySets.Owners.Users = []string{testdata.User.Username}
	for _, name := range policySets {
		ctx.PolicySets.PolicySets = append(ctx.PolicySets.PolicySets, valid.PolicySet{Name: name, ApproveCount: 1})
	}
	return ctx
}

func TestPolicyCheck_ErrorsAreNotViolations(t *testing.T) {
	passed := conftestOutput(t, "policy1", "1 test, 1 passed", true, ".+")
	failed := conftestOutput(t, "policy1", "FAIL - no", false, ".+")
	violation := errors.Join(nil, fmt.Errorf("policy_set: policy1: conftest: %w", models.ErrPoliciesFailed))
	for _, c := range []struct {
		description string
		output      string
		err         error
		stepErr     error
		policySets  []string
		expErr      string
		expFailure  string
	}{
		{"passed", passed, nil, nil, []string{"policy1"}, "", ""},
		{"violation", failed, violation, nil, []string{"policy1"}, "", "Some policy sets did not pass."},
		{"plain error", "", errors.New("conftest crashed"), nil, []string{"policy1"}, "conftest crashed", ""},
		{"joined error", failed, errors.Join(nil, errors.New("conftest crashed")), nil, []string{"policy1"}, "conftest crashed", ""},
		{"error that quotes a violation", failed, errors.New("crashed: some policies failed"), nil, []string{"policy1"}, "crashed: some policies failed", ""},
		{"later step", passed, nil, errors.New("upload failed"), []string{"policy1"}, "upload failed", ""},
		{"policy set without a result", passed, nil, nil, []string{"policy1", "policy2"}, "policy set policy2 has no result", ""},
	} {
		t.Run(c.description, func(t *testing.T) {
			runner, check := policyRunner(t)
			When(check.Run(Any[command.ProjectContext](), Any[[]string](), Any[string](), Any[map[string]string]())).ThenReturn(c.output, c.err)
			ctx := policyContext(t, c.policySets...)
			if c.stepErr != nil {
				ctx.Steps = append(ctx.Steps, valid.Step{StepName: "init"})
				initRunner := mocks.NewMockStepRunner()
				When(initRunner.Run(Any[command.ProjectContext](), Any[[]string](), Any[string](), Any[map[string]string]())).ThenReturn("", c.stepErr)
				runner.InitStepRunner = initRunner
			}

			res := runner.PolicyCheck(ctx)

			Equals(t, c.expFailure, res.Failure)
			if c.expErr == "" {
				Ok(t, res.Error)
				Assert(t, res.PolicyCheckResults != nil, "expected results")
				return
			}
			ErrEquals(t, c.expErr, res.Error)
			Assert(t, res.PolicyCheckResults == nil, "an unfinished check has no results")
		})
	}
}

func TestApprovePolicies_OnlyFinishedChecks(t *testing.T) {
	stalePass := []models.PolicySetStatus{{PolicySetName: "policy1", Passed: true}}
	violation := []models.PolicySetStatus{{PolicySetName: "policy1"}}
	for _, c := range []struct {
		description string
		check       models.PolicyCheckState
		status      models.ProjectPlanStatus
		policies    []models.PolicySetStatus
		required    bool
		expFailure  string
	}{
		{"errored", models.PolicyCheckErrored, models.ErroredPolicyCheckStatus, nil, true, "didn't finish"},
		{"errored after an earlier pass", models.PolicyCheckErrored, models.ErroredPolicyCheckStatus, stalePass, true, "didn't finish"},
		{"errored after an earlier violation", models.PolicyCheckErrored, models.ErroredPolicyCheckStatus, violation, true, "didn't finish"},
		{"errored, recorded without a state", "", models.ErroredPolicyCheckStatus, nil, true, "didn't finish"},
		{"not checked", models.PolicyCheckPending, models.PlannedPlanStatus, stalePass, true, "haven't been checked"},
		{"violation", models.PolicyCheckFailed, models.ErroredPolicyCheckStatus, violation, true, ""},
		{"violation, recorded without a state", "", models.ErroredPolicyCheckStatus, violation, true, ""},
		{"no policies apply", "", models.PlannedPlanStatus, nil, false, ""},
	} {
		t.Run(c.description, func(t *testing.T) {
			runner, _ := policyRunner(t)
			ctx := policyContext(t, "policy1")
			ctx.ProjectPolicyCheck, ctx.ProjectPlanStatus, ctx.ProjectPolicyStatus, ctx.PolicyCheckRequired = c.check, c.status, slices.Clone(c.policies), c.required

			res := runner.ApprovePolicies(ctx)

			Ok(t, res.Error)
			if c.expFailure == "" {
				Equals(t, "", res.Failure)
				return
			}
			Assert(t, strings.Contains(res.Failure, c.expFailure), "got %q", res.Failure)
			Assert(t, res.PolicyCheckResults == nil, "nothing was approved")
		})
	}
}

// The comment must not suggest to approve what can't be approved.
func TestRenderPolicyCheck_SuggestsApprovalOnlyForViolations(t *testing.T) {
	r := events.NewMarkdownRenderer(false, false, false, false, false, false, "", "atlantis", false, false)
	errored := command.ProjectResult{Command: command.PolicyCheck, RepoRelDir: "a", ProjectCommandOutput: command.ProjectCommandOutput{Error: errors.New("conftest crashed")}}
	failed := command.ProjectResult{Command: command.PolicyCheck, RepoRelDir: "b", ProjectCommandOutput: command.ProjectCommandOutput{
		Failure: "Some policy sets did not pass.", PolicyCheckResults: &models.PolicyCheckResults{PolicySetResults: []models.PolicySetResult{{PolicySetName: "policy1", ReqApprovalCount: 1}}},
	}}
	ctx := &command.Context{Log: logging.NewNoopLogger(t), Pull: models.PullRequest{BaseRepo: models.Repo{VCSHost: models.VCSHost{Type: models.Github}}}}
	for _, c := range []struct {
		results []command.ProjectResult
		exp     bool
	}{
		{[]command.ProjectResult{errored}, false},
		{[]command.ProjectResult{errored, errored}, false},
		{[]command.ProjectResult{failed}, true},
		{[]command.ProjectResult{errored, failed}, true},
	} {
		out := r.Render(ctx, command.Result{ProjectResults: c.results}, &events.CommentCommand{Name: command.PolicyCheck})
		Equals(t, c.exp, strings.Contains(out, "approve_policies"))
		Assert(t, strings.Contains(out, "atlantis plan"), "must say how to run the check again")
	}
}
