// Copyright 2025 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"fmt"

	"github.com/runatlantis/atlantis/server/core/db"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
)

type DBUpdater struct {
	Database db.Database
	// ApplyStatusGuard, if set, takes back a successful apply status before
	// plans are discarded. Used in federation mode.
	ApplyStatusGuard *ApplyStatusGuard
}

func (c *DBUpdater) updateDB(ctx *command.Context, pull models.PullRequest, results []command.ProjectResult) (models.PullStatus, error) {
	if len(results) == 0 && pull.HeadCommit != "" {
		pullStatus, err := c.Database.GetPullStatus(pull)
		if err != nil {
			return models.PullStatus{}, err
		}
		if pullStatus != nil && !pullStatusFreshForPull(pull, pullStatus.Pull) {
			ctx.Log.Debug("ignoring empty result from pull head %q base %q because current plan status is for head %q base %q", pull.HeadCommit, pull.BaseBranch, pullStatus.Pull.HeadCommit, pullStatus.Pull.BaseBranch)
			return *pullStatus, nil
		}
	}

	if staleApplyResultForCurrentPull(pull, results) {
		pullStatus, err := c.Database.GetPullStatus(pull)
		if err != nil {
			return models.PullStatus{}, err
		}
		if pullStatus != nil && !pullStatusFreshForPull(pull, pullStatus.Pull) {
			ctx.Log.Debug("ignoring stale apply result from pull head %q base %q because current plan status is for head %q base %q", pull.HeadCommit, pull.BaseBranch, pullStatus.Pull.HeadCommit, pullStatus.Pull.BaseBranch)
			return *pullStatus, nil
		}
	}

	// Filter out results that errored due to the directory not existing. We
	// don't store these in the database because they would never be "apply-able"
	// and so the pull request would always have errors.
	var filtered []command.ProjectResult
	skippedStaleCommandHead := false
	for _, r := range results {
		if _, ok := r.Error.(DirNotExistErr); ok {
			ctx.Log.Debug("ignoring error result from project at dir %q workspace %q because it is dir not exist error", r.RepoRelDir, r.Workspace)
			continue
		}
		if errors.Is(r.Error, errStaleCommandHead) {
			ctx.Log.Debug("ignoring stale command-head result from project at dir %q workspace %q project %q", r.RepoRelDir, r.Workspace, r.ProjectName)
			skippedStaleCommandHead = true
			continue
		}
		filtered = append(filtered, r)
	}
	if skippedStaleCommandHead && len(filtered) == 0 {
		pullStatus, err := c.Database.GetPullStatus(pull)
		if err != nil {
			return models.PullStatus{}, err
		}
		if pullStatus != nil {
			return *pullStatus, nil
		}
		return models.PullStatus{Pull: pull}, nil
	}
	ctx.Log.Debug("updating DB with pull results")
	return c.Database.UpdatePullWithResults(pull, filtered)
}

func staleApplyResultForCurrentPull(pull models.PullRequest, results []command.ProjectResult) bool {
	if pull.HeadCommit == "" {
		return false
	}
	for _, result := range results {
		if result.Command == command.Apply {
			return true
		}
	}
	return false
}

func (c *DBUpdater) replaceDB(ctx *command.Context, pull models.PullRequest, results []command.ProjectResult) (models.PullStatus, error) {
	if err := c.Database.DeletePullStatus(pull); err != nil {
		return models.PullStatus{}, err
	}
	return c.updateDB(ctx, pull, results)
}

// invalidateChangedProjects records that the projects whose state an import or
// state rm changed, or may have changed, have to be planned again.
func (c *DBUpdater) invalidateChangedProjects(ctx *command.Context, pull models.PullRequest, results []command.ProjectResult) error {
	pullStatus, err := c.Database.GetPullStatus(pull)
	if err != nil {
		return err
	}
	if pullStatus == nil || !pullStatusFreshForPull(pull, pullStatus.Pull) {
		return nil
	}

	var changed []command.ProjectResult
	for _, res := range results {
		if invalidatesRecordedResult(res, findProjectInPullStatus(pullStatus, res.Workspace, res.RepoRelDir, res.ProjectName)) {
			changed = append(changed, res)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	_, err = c.updateDB(ctx, pull, changed)
	return err
}

// invalidatesRecordedResult reports whether res, the result of an import or
// state rm, replaces what is recorded for its project, which is nil if nothing
// is. This isn't about whether a plan could be applied: a project that is
// already applied no longer matches its state either.
func invalidatesRecordedResult(res command.ProjectResult, recorded *models.ProjectStatus) bool {
	if _, ok := errors.AsType[StateChangeFailedErr](res.Error); ok {
		// Also if nothing is recorded, or the apply status would become
		// successful again.
		return true
	}
	if res.Error != nil || res.Failure != "" || (res.ImportSuccess == nil && res.StateRmSuccess == nil) {
		return false // Nothing ran.
	}
	// A failed plan must keep blocking applies until the next plan. A discarded
	// one doesn't.
	return recorded != nil && recorded.Status != models.ErroredPlanStatus
}

// runDiscarding runs a command that changes state and discards the plans of its
// projects, and records that.
func (c *DBUpdater) runDiscarding(ctx *command.Context, cmds []command.ProjectContext, run prjCmdRunnerFunc) command.Result {
	if len(cmds) == 0 {
		return runProjectCmds(cmds, run)
	}
	finish, err := c.ApplyStatusGuard.Start(ctx.Log, ctx.Pull)
	if err == nil && c.ApplyStatusGuard != nil {
		if err = c.ApplyStatusGuard.Instances.CheckNotMerged(ctx.Log, ctx.Pull); err != nil {
			finish()
		}
	}
	if err != nil {
		ctx.CommandHasErrors = true
		return command.Result{Error: fmt.Errorf("%w; nothing was changed, try again", err)}
	}
	result := runProjectCmds(cmds, run)
	if err := c.invalidateChangedProjects(ctx, ctx.Pull, result.ProjectResults); err != nil {
		result.Error = fmt.Errorf("writing discarded plan status: %w", err)
		ctx.CommandHasErrors = true
		return result
	}
	finish()
	return result
}
