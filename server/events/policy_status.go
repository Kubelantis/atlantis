// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"slices"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
)

// policyChecksFailed returns true if the latest policy results recorded for
// project are neither passing nor approved. Its status alone doesn't tell: a
// later plan replaces it, but not the policy results.
func policyChecksFailed(project models.ProjectStatus, policySets valid.PolicySets) bool {
	switch project.Status {
	case models.ErroredPolicyCheckStatus:
		return true
	case models.PassedPolicyCheckStatus, models.AppliedPlanStatus:
		return false
	}
	return !command.PoliciesCleared(project.PolicyStatus, policySets)
}

// combinedPolicyStatus returns the policy check status of a pull request,
// going by all of its recorded projects.
func combinedPolicyStatus(pullStatus models.PullStatus, policySets valid.PolicySets) (models.CommitStatus, models.ProjectCounts) {
	counts := models.ProjectCounts{Total: len(pullStatus.Projects)}
	pending := false
	for _, project := range pullStatus.Projects {
		switch {
		case policyChecksFailed(project, policySets):
			counts.Errored++
		case project.PolicyCheckPending && project.Status != models.AppliedPlanStatus:
			pending = true
		case project.Status == models.PassedPolicyCheckStatus:
			counts.Success++
		}
	}
	switch {
	case counts.Errored > 0:
		return models.FailedCommitStatus, counts
	case pending:
		return models.PendingCommitStatus, counts
	}
	return models.SuccessCommitStatus, counts
}

// withPolicyChecksPending returns plan results with those marked whose
// policies are to be checked. If that doesn't happen, because another project
// failed to plan or the server stopped, the project isn't taken as passing.
func withPolicyChecksPending(results []command.ProjectResult, policyCheckCmds []command.ProjectContext) []command.ProjectResult {
	marked := slices.Clone(results)
	for i := range marked {
		result := &marked[i]
		result.PolicyCheckPending = result.PlanSuccess != nil && slices.ContainsFunc(policyCheckCmds, func(cmd command.ProjectContext) bool {
			return cmd.Workspace == result.Workspace && cmd.RepoRelDir == result.RepoRelDir && cmd.ProjectName == result.ProjectName
		})
	}
	return marked
}

// PublishRecordedPolicyStatus sets the policy check status after a command
// that checked no policies. Projects it didn't touch may have failed earlier.
func PublishRecordedPolicyStatus(ctx *command.Context, updater CommitStatusUpdater, fetcher PullStatusFetcher, policySets valid.PolicySets) {
	pullStatus, err := fetcher.GetPullStatus(ctx.Pull)
	if err != nil {
		ctx.Log.Err("reading the recorded policy checks: %s", err)
		if err := updater.UpdateCombined(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull, models.FailedCommitStatus, command.PolicyCheck); err != nil {
			ctx.Log.Warn("unable to update commit status: %s", err)
		}
		return
	}
	status, counts := models.SuccessCommitStatus, models.ProjectCounts{}
	if pullStatus != nil {
		if err := pullStatusFreshnessError(ctx.Pull, pullStatus.Pull, "recorded policy check status"); err != nil {
			ctx.Log.Warn("setting the policy check status to pending because %s", err)
			status = models.PendingCommitStatus
		} else {
			status, counts = combinedPolicyStatus(*pullStatus, policySets)
		}
	}
	if status == models.SuccessCommitStatus && counts.Success == 0 {
		// Some users require the status to be passing for all pull requests,
		// also when there are no policies to check.
		counts = models.ProjectCounts{}
	}
	if err := updater.UpdateCombinedCount(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull, status, command.PolicyCheck, counts); err != nil {
		ctx.Log.Warn("unable to update commit status: %s", err)
	}
}
