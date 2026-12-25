// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"fmt"
	"strings"

	"github.com/runatlantis/atlantis/server/core/federation"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/logging"
)

// InstanceStatusClient reads what an instance needs to know about the others
// from GitHub.
type InstanceStatusClient interface {
	// LatestStatuses returns the latest status of commit for each of contexts
	// that has one.
	LatestStatuses(logger logging.SimpleLogging, repo models.Repo, commit string, contexts []string) (map[string]models.ReportedStatus, error)
	// PullIsMerged reports whether pull has been merged.
	PullIsMerged(logger logging.SimpleLogging, pull models.PullRequest) (bool, error)
}

// InstanceGate tells whether every instance of a federation mode installation
// is done with a pull request, going by their commit statuses.
type InstanceGate struct {
	Client InstanceStatusClient
	Map    *federation.Map
}

// instanceStatusCommands are the commands whose combined status every instance
// reports for every commit.
var instanceStatusCommands = []command.Name{command.Plan, command.PolicyCheck, command.Apply}

// NotDone returns why pull can't be merged yet, or "" if the plan, policy
// check and apply statuses of every instance are successful on its head
// commit. A status set by anyone but the instance's own app doesn't count.
func (g *InstanceGate) NotDone(logger logging.SimpleLogging, pull models.PullRequest) (string, error) {
	if pull.HeadCommit == "" {
		return "", errors.New("the pull request has no head commit")
	}
	var contexts []string
	for _, instance := range g.Map.Instances() {
		for _, name := range instanceStatusCommands {
			contexts = append(contexts, combinedStatusContext(instance.StatusName, name))
		}
	}
	statuses, err := g.Client.LatestStatuses(logger, pull.BaseRepo, pull.HeadCommit, contexts)
	if err != nil {
		return "", fmt.Errorf("reading the commit statuses of all instances: %w", err)
	}
	for _, instance := range g.Map.Instances() {
		for _, name := range instanceStatusCommands {
			context := combinedStatusContext(instance.StatusName, name)
			status, ok := statuses[context]
			switch {
			case !ok:
				return fmt.Sprintf("instance %q hasn't set status %q", instance.Name, context), nil
			// The [bot] suffix is only for apps: a user can't have it.
			case !strings.EqualFold(status.Creator, instance.Bot+"[bot]"):
				return fmt.Sprintf("status %q was set by %q, not by the app of instance %q", context, status.Creator, instance.Name), nil
			case !status.Success:
				return fmt.Sprintf("status %q of instance %q isn't successful", context, instance.Name), nil
			}
		}
	}
	return "", nil
}

// publishUnapplied sets the apply status to pending if a project isn't
// applied. Discarding a plan can leave an earlier successful status behind,
// which the other instances would take as done.
func publishUnapplied(logger logging.SimpleLogging, updater CommitStatusUpdater, pullStatus *models.PullStatus) {
	if updater == nil || pullStatus == nil {
		return
	}
	noChanges := pullStatus.StatusCount(models.PlannedNoChangesPlanStatus)
	counts := models.ProjectCounts{
		Success:   pullStatus.StatusCount(models.AppliedPlanStatus) + noChanges,
		Total:     len(pullStatus.Projects),
		Errored:   pullStatus.StatusCount(models.ErroredApplyStatus),
		NoChanges: noChanges,
	}
	if counts.Success == counts.Total || counts.Errored > 0 {
		return
	}
	if err := updater.UpdateCombinedCount(logger, pullStatus.Pull.BaseRepo, pullStatus.Pull, models.PendingCommitStatus, command.Apply, counts); err != nil {
		logger.Warn("unable to update commit status: %s", err)
	}
}
