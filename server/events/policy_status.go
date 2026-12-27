// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
)

// policyCheckState returns the state of project's policy check. A pass doesn't
// count if policySets now needs more approvals than were given.
func policyCheckState(project models.ProjectStatus, policySets valid.PolicySets) models.PolicyCheckState {
	cleared := command.PoliciesCleared(project.PolicyStatus, policySets)
	switch project.PolicyCheck {
	case models.PolicyCheckPassed:
		if !cleared {
			return models.PolicyCheckFailed
		}
		return models.PolicyCheckPassed
	case models.PolicyCheckFailed, models.PolicyCheckErrored:
		return project.PolicyCheck
	case models.PolicyCheckNotRequired:
		// Records from before the state was stored have only these.
		switch {
		case project.Status == models.PassedPolicyCheckStatus:
			return models.PolicyCheckPassed
		case project.Status == models.ErroredPolicyCheckStatus,
			!cleared && project.Status != models.AppliedPlanStatus:
			return models.PolicyCheckFailed
		}
		return models.PolicyCheckNotRequired
	}
	return models.PolicyCheckPending
}

// combinedPolicyStatus returns the policy check status of a pull request,
// going by all of its recorded projects.
func combinedPolicyStatus(pullStatus models.PullStatus, policySets valid.PolicySets) (models.CommitStatus, models.ProjectCounts) {
	counts := models.ProjectCounts{Total: len(pullStatus.Projects)}
	status := models.SuccessCommitStatus
	for _, project := range pullStatus.Projects {
		switch policyCheckState(project, policySets) {
		case models.PolicyCheckPassed:
			counts.Success++
		case models.PolicyCheckFailed, models.PolicyCheckErrored:
			counts.Errored++
		case models.PolicyCheckPending:
			status = models.PendingCommitStatus
		}
	}
	if counts.Errored > 0 {
		status = models.FailedCommitStatus
	}
	return status, counts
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
