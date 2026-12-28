// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"fmt"

	"github.com/runatlantis/atlantis/server/core/db"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/logging"
)

// ApplyStatusGuard replaces the apply status before a command discards plans.
// Without that, another federation mode instance could merge on an earlier
// successful status although a project isn't applied any more. A nil guard does
// nothing.
type ApplyStatusGuard struct {
	Updater   CommitStatusUpdater
	Instances *InstanceGate
	Database  db.Database
}

// Start sets the apply status of pull to pending. If it returns an error,
// nothing may be discarded. Otherwise finish sets the status that the recorded
// projects have by then. If the discard couldn't be recorded, don't call it: the
// status must stay pending.
//
// It does nothing if no projects are recorded for the commit of pull, because
// then there is nothing to discard.
func (g *ApplyStatusGuard) Start(logger logging.SimpleLogging, pull models.PullRequest) (finish func(), err error) {
	if g == nil {
		return func() {}, nil
	}
	recorded, err := g.Database.GetPullStatus(pull)
	if err != nil {
		return nil, fmt.Errorf("reading the pull status: %w", err)
	}
	if recorded == nil || !pullStatusFreshForPull(pull, recorded.Pull) {
		return func() {}, nil
	}
	if err := g.Updater.UpdateCombined(logger, recorded.Pull.BaseRepo, recorded.Pull, models.PendingCommitStatus, command.Apply); err != nil {
		return nil, fmt.Errorf("setting the apply status to pending: %w", err)
	}
	return func() { g.publish(logger, pull) }, nil
}

func (g *ApplyStatusGuard) publish(logger logging.SimpleLogging, pull models.PullRequest) {
	recorded, err := g.Database.GetPullStatus(pull)
	if err != nil {
		logger.Err("leaving the apply status pending because the pull status can't be read: %s", err)
		return
	}
	if recorded == nil || !pullStatusFreshForPull(pull, recorded.Pull) {
		return
	}
	status, counts := combinedApplyStatus(*recorded)
	if err := g.Updater.UpdateCombinedCount(logger, recorded.Pull.BaseRepo, recorded.Pull, status, command.Apply, counts); err != nil {
		logger.Warn("unable to update commit status: %s", err)
	}
}

// combinedApplyStatus returns the apply status of a pull request, going by its
// recorded projects.
func combinedApplyStatus(pullStatus models.PullStatus) (models.CommitStatus, models.ProjectCounts) {
	noChanges := pullStatus.StatusCount(models.PlannedNoChangesPlanStatus)
	counts := models.ProjectCounts{
		Success:   pullStatus.StatusCount(models.AppliedPlanStatus) + noChanges,
		Total:     len(pullStatus.Projects),
		Errored:   pullStatus.StatusCount(models.ErroredApplyStatus),
		NoChanges: noChanges,
	}
	switch {
	case counts.Errored > 0:
		return models.FailedCommitStatus, counts
	case counts.Success < counts.Total:
		// There are plans that haven't been applied yet.
		return models.PendingCommitStatus, counts
	}
	return models.SuccessCommitStatus, counts
}
