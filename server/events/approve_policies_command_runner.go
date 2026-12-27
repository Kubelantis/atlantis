// Copyright 2025 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"fmt"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/vcs"
)

func NewApprovePoliciesCommandRunner(
	commitStatusUpdater CommitStatusUpdater,
	prjCommandBuilder ProjectApprovePoliciesCommandBuilder,
	prjCommandRunner ProjectApprovePoliciesCommandRunner,
	pullUpdater *PullUpdater,
	dbUpdater *DBUpdater,
	SilenceNoProjects bool,
	silenceVCSStatusNoProjects bool,
	vcsClient vcs.Client,
) *ApprovePoliciesCommandRunner {
	return &ApprovePoliciesCommandRunner{
		commitStatusUpdater:        commitStatusUpdater,
		prjCmdBuilder:              prjCommandBuilder,
		prjCmdRunner:               prjCommandRunner,
		pullUpdater:                pullUpdater,
		dbUpdater:                  dbUpdater,
		SilenceNoProjects:          SilenceNoProjects,
		silenceVCSStatusNoProjects: silenceVCSStatusNoProjects,
		vcsClient:                  vcsClient,
	}
}

type ApprovePoliciesCommandRunner struct {
	commitStatusUpdater CommitStatusUpdater
	pullUpdater         *PullUpdater
	dbUpdater           *DBUpdater
	prjCmdBuilder       ProjectApprovePoliciesCommandBuilder
	prjCmdRunner        ProjectApprovePoliciesCommandRunner
	// SilenceNoProjects is whether Atlantis should respond to PRs if no projects
	// are found
	SilenceNoProjects          bool
	silenceVCSStatusNoProjects bool
	vcsClient                  vcs.Client
	// FederationMode is true if other instances rely on this server's
	// statuses to know when the pull request can be merged.
	FederationMode bool
	// PolicySets are the configured policies, which say how many approvals a
	// failed one needs.
	PolicySets valid.PolicySets
}

func (a *ApprovePoliciesCommandRunner) Run(ctx *command.Context, cmd *CommentCommand) {
	baseRepo := ctx.Pull.BaseRepo
	pull := ctx.Pull

	if cmd.IsShared() && ctx.PullStatus == nil {
		// The command is for the instances that planned something.
		ctx.Log.Info("ignoring shared approve_policies command because this instance hasn't planned the pull request")
		return
	}

	projectCmds, err := a.prjCmdBuilder.BuildApprovePoliciesCommands(ctx, cmd)
	if MarkCommandSkippedIfIgnoredTargetedDir(ctx, cmd.CommandName(), err) {
		return
	}
	if err != nil {
		if statusErr := a.commitStatusUpdater.UpdateCombined(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull, models.FailedCommitStatus, command.PolicyCheck); statusErr != nil {
			ctx.Log.Warn("unable to update commit status: %s", statusErr)
		}
		a.pullUpdater.updatePull(ctx, cmd, command.Result{Error: err})
		return
	}

	if err := a.commitStatusUpdater.UpdateCombined(ctx.Log, baseRepo, pull, models.PendingCommitStatus, command.PolicyCheck); err != nil {
		ctx.Log.Warn("unable to update commit status: %s", err)
		if a.FederationMode {
			// Other instances could merge on the earlier status, for example
			// after approvals are cleared.
			ctx.CommandHasErrors = true
			a.pullUpdater.updatePull(ctx, cmd, command.Result{Error: fmt.Errorf("setting the policy check status to pending: %w; nothing was changed, try again", err)})
			return
		}
	}

	// In federation mode go on without responding, because the status must
	// reflect the recorded projects.
	respond := len(projectCmds) > 0 || (!a.SilenceNoProjects && !cmd.IsShared())
	if !respond && !a.FederationMode {
		ctx.Log.Info("determined there was no project to run approve_policies in")
		if !a.silenceVCSStatusNoProjects {
			PublishRecordedPolicyStatus(ctx, a.commitStatusUpdater, a.dbUpdater.Database, a.PolicySets)
		}
		return
	}

	result := runProjectCmds(projectCmds, a.prjCmdRunner.ApprovePolicies)

	if respond {
		a.pullUpdater.updatePull(
			ctx,
			cmd,
			result,
		)
	}

	pullStatus, err := a.dbUpdater.updateDB(ctx, pull, result.ProjectResults)
	if err != nil {
		ctx.Log.Err("writing results: %s", err)
		if err := a.commitStatusUpdater.UpdateCombined(ctx.Log, baseRepo, pull, models.FailedCommitStatus, command.PolicyCheck); err != nil {
			ctx.Log.Warn("unable to update commit status: %s", err)
		}
		return
	}

	if err := pullStatusFreshnessError(pull, pullStatus.Pull, "recorded policy check status"); err != nil {
		ctx.Log.Warn("leaving the policy check status pending because %s", err)
		return
	}
	a.updateCommitStatus(ctx, pullStatus)
}

func (a *ApprovePoliciesCommandRunner) ShouldSkipPreWorkflowHooks(ctx *command.Context, cmd *CommentCommand) bool {
	return MarkCommandSkippedIfIgnoredTarget(ctx, cmd.CommandName(), cmd, a.prjCmdBuilder)
}

func (a *ApprovePoliciesCommandRunner) updateCommitStatus(ctx *command.Context, pullStatus models.PullStatus) {
	status, counts := combinedPolicyStatus(pullStatus, a.PolicySets)
	if err := a.commitStatusUpdater.UpdateCombinedCount(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull, status, command.PolicyCheck, counts); err != nil {
		ctx.Log.Warn("unable to update commit status: %s", err)
	}
}
