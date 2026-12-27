// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"fmt"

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
// commit. A status set by anyone but the instance's own account doesn't count.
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
			case !instance.HasLogin(status.Creator):
				return fmt.Sprintf("status %q was set by %q, not by %q, the account of instance %q", context, status.Creator, instance.Login(), instance.Name), nil
			case !status.Success:
				return fmt.Sprintf("status %q of instance %q isn't successful", context, instance.Name), nil
			}
		}
	}
	return "", nil
}

// CheckNotMerged returns an error if pull is merged or that can't be read.
// Another instance may have merged it just before this instance's status became
// pending. A nil gate checks nothing.
func (g *InstanceGate) CheckNotMerged(logger logging.SimpleLogging, pull models.PullRequest) error {
	if g == nil {
		return nil
	}
	merged, err := g.Client.PullIsMerged(logger, pull)
	if err != nil {
		return fmt.Errorf("checking whether another instance has merged the pull request: %w", err)
	}
	if merged {
		return errors.New("another instance has merged the pull request")
	}
	return nil
}
