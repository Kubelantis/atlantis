// Copyright 2025 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"fmt"

	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/vcs"
)

type AutoMerger struct {
	VCSClient             vcs.Client
	GlobalAutomerge       bool
	GlobalAutomergeMethod string
	// Instances, if set, holds back the merge until every federation mode
	// instance is done with the pull request.
	Instances *InstanceGate
}

func (c *AutoMerger) automerge(ctx *command.Context, pullStatus models.PullStatus, deleteSourceBranchOnMerge bool, mergeMethod string) {
	// We only automerge if all projects have been successfully applied.
	for _, p := range pullStatus.Projects {
		if p.Status != models.AppliedPlanStatus {
			ctx.Log.Info("not automerging because project at dir %q, workspace %q has status %q", p.RepoRelDir, p.Workspace, p.Status.String())
			return
		}
	}

	if c.Instances != nil {
		if c.alreadyMerged(ctx) {
			return
		}
		// This comes last, with nothing slow after it: an instance that starts
		// a command sets its status to pending, which must be seen here.
		waiting, err := c.Instances.NotDone(ctx.Log, ctx.Pull)
		if err != nil {
			ctx.Log.Err("not automerging: %s", err)
			return
		}
		if waiting != "" {
			ctx.Log.Info("not automerging because %s", waiting)
			return
		}
	} else {
		c.commentAutomerge(ctx)
	}

	// Fall back to the server-side default merge method when the comment
	// command didn't specify one with --auto-merge-method.
	if mergeMethod == "" {
		mergeMethod = c.GlobalAutomergeMethod
	}

	// Make the API call to perform the merge.
	ctx.Log.Info("automerging pull request")
	var pullOptions models.PullRequestOptions
	pullOptions.DeleteSourceBranchOnMerge = deleteSourceBranchOnMerge
	pullOptions.MergeMethod = mergeMethod
	if c.Instances != nil {
		// The statuses were read for this commit only.
		pullOptions.HeadCommit = ctx.Pull.HeadCommit
	}
	err := c.VCSClient.MergePull(ctx.Log, ctx.Pull, pullOptions)

	if err != nil {
		if c.Instances != nil && c.alreadyMerged(ctx) {
			return
		}
		ctx.Log.Err("automerging failed: %s", err)

		failureComment := fmt.Sprintf("Automerging failed:\n```\n%s\n```", err)
		if commentErr := c.VCSClient.CreateComment(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull.Num, failureComment, command.Apply.String()); commentErr != nil {
			ctx.Log.Err("failed to comment about automerge failing: %s", err)
		}
		return
	}
	if c.Instances != nil {
		c.commentAutomerge(ctx)
	}
}

// commentAutomerge says that the pull request is automerged.
func (c *AutoMerger) commentAutomerge(ctx *command.Context) {
	if err := c.VCSClient.CreateComment(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull.Num, automergeComment, command.Apply.String()); err != nil {
		ctx.Log.Err("failed to comment about automerge: %s", err)
		// Commenting isn't required so continue.
	}
}

// alreadyMerged reports whether another instance merged the pull request. Two
// that finish together may both find that all are done.
func (c *AutoMerger) alreadyMerged(ctx *command.Context) bool {
	merged, err := c.Instances.Client.PullIsMerged(ctx.Log, ctx.Pull)
	if err != nil {
		ctx.Log.Warn("checking whether the pull request is merged: %s", err)
		return false
	}
	if merged {
		ctx.Log.Info("another instance has merged the pull request")
	}
	return merged
}

// automergeEnabled returns true if automerging is enabled in this context.
func (c *AutoMerger) automergeEnabled(projectCmds []command.ProjectContext) bool {
	// Use project automerge settings if projects exist; otherwise, use global automerge settings.
	automerge := c.GlobalAutomerge
	if len(projectCmds) > 0 {
		automerge = projectCmds[0].AutomergeEnabled
	}
	return automerge
}

// deleteSourceBranchOnMergeEnabled returns true if we should delete the source branch on merge in this context.
func (c *AutoMerger) deleteSourceBranchOnMergeEnabled(projectCmds []command.ProjectContext) bool {
	//check if this repo is configured for automerging.
	return (len(projectCmds) > 0 && projectCmds[0].DeleteSourceBranchOnMerge)
}
