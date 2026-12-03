// Copyright 2025 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/runatlantis/atlantis/server/core/config"
	configraw "github.com/runatlantis/atlantis/server/core/config/raw"
	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/runtime"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/vcs"
)

//go:generate go tool pegomock generate --package mocks -o mocks/mock_pre_workflow_hook_url_generator.go PreWorkflowHookURLGenerator

// PreWorkflowHookURLGenerator generates urls to view the pre workflow progress.
type PreWorkflowHookURLGenerator interface {
	GenerateProjectWorkflowHookURL(hookID string) (string, error)
}

//go:generate go tool pegomock generate --package mocks -o mocks/mock_pre_workflows_hooks_command_runner.go PreWorkflowHooksCommandRunner

type PreWorkflowHooksCommandRunner interface {
	RunPreHooks(ctx *command.Context, cmd *CommentCommand) error
}

type PreWorkflowHooksConfiguredChecker interface {
	HasPreWorkflowHooks(ctx *command.Context) bool
}

// DefaultPreWorkflowHooksCommandRunner is the first step when processing a workflow hook commands.
type DefaultPreWorkflowHooksCommandRunner struct {
	InstanceSelector      InstanceProjectSelector
	ParserValidator       *config.ParserValidator
	ProjectFinder         ProjectFinder
	AutoDetectModuleFiles string
	AutoDiscoverMode      string
	VCSClient             vcs.Client                    `validate:"required"`
	WorkingDirLocker      WorkingDirLocker              `validate:"required"`
	WorkingDir            WorkingDir                    `validate:"required"`
	GlobalCfg             valid.GlobalCfg               `validate:"required"`
	PreWorkflowHookRunner runtime.PreWorkflowHookRunner `validate:"required"`
	CommitStatusUpdater   CommitStatusUpdater           `validate:"required"`
	Router                PreWorkflowHookURLGenerator   `validate:"required"`
}

// RunPreHooks runs pre_workflow_hooks when PR is opened or updated.
func (w *DefaultPreWorkflowHooksCommandRunner) RunPreHooks(ctx *command.Context, cmd *CommentCommand) error {
	if cmd != nil && cmd.Name == command.Autoplan {
		expected := ""
		if scope := w.InstanceSelector.Scope; scope != nil {
			expected = scope.ExecutableName
		}
		if cmd.AutoplanExecutable != expected {
			ctx.Log.Debug("ignoring autoplan addressed to executable %q, expected %q", cmd.AutoplanExecutable, expected)
			ctx.CommandSkipped = true
			return nil
		}
	}
	if cmd != nil && cmd.RepoRelDir != "" {
		if err := w.InstanceSelector.AuthorizeDir(cmd.RepoRelDir); err != nil {
			ctx.Log.Debug("ignoring pre-workflow hooks for foreign project directory %q", cmd.RepoRelDir)
			ctx.CommandSkipped = true
			return nil
		}
	}
	preWorkflowHooks := w.preWorkflowHooks(ctx)

	// Test/minimal runners without config parsing preserve the legacy no-hook
	// fast path. Production runners preflight repo requirements even when no
	// executable hooks are configured.
	if len(preWorkflowHooks) == 0 && w.ParserValidator == nil {
		return nil
	}

	ctx.Log.Info("Pre-workflow hooks configured, running...")

	unlockFn, err := w.WorkingDirLocker.TryLock(ctx.Pull.BaseRepo, ctx.Pull.Num, DefaultWorkspace, DefaultRepoRelDir, "", cmd.Name, WorkingDirLockMetadataForPull(ctx.Pull))
	if err != nil {
		return err
	}
	ctx.Log.Debug("got workspace lock")
	defer unlockFn()

	repoDir, err := w.WorkingDir.Clone(ctx.Log, ctx.HeadRepo, ctx.Pull, DefaultWorkspace)
	if err != nil {
		return err
	}
	if w.InstanceSelector.Scope != nil {
		hasOwnedWork, err := w.hasOwnedWork(ctx, cmd, repoDir)
		if err != nil {
			return err
		}
		if !hasOwnedWork {
			ctx.Log.Debug("ignoring pre-workflow hooks because instance %q has no affected projects", w.InstanceSelector.Scope.Name)
			ctx.CommandSkipped = true
			ctx.AutoplanHasNoOwnedWork = cmd.Name == command.Autoplan
			return nil
		}
	}
	if err := w.validateReviewerGate(ctx, cmd, repoDir); err != nil {
		ctx.CommandSkipped = true
		return err
	}
	if len(preWorkflowHooks) == 0 {
		return nil
	}

	var escapedArgs []string
	if cmd != nil {
		escapedArgs = escapeArgs(cmd.Flags)
	}

	err = w.runHooks(
		models.WorkflowHookCommandContext{
			BaseRepo:           ctx.Pull.BaseRepo,
			HeadRepo:           ctx.HeadRepo,
			Log:                ctx.Log,
			Pull:               ctx.Pull,
			User:               ctx.User,
			Verbose:            false,
			EscapedCommentArgs: escapedArgs,
			CommandName:        cmd.Name.String(),
			API:                ctx.API,
			ProjectName:        cmd.ProjectName,
			SuppressJobOutput:  ctx.SuppressJobOutput,
		},
		preWorkflowHooks, repoDir, ctx.SuppressVCSStatus)

	if err != nil {
		ctx.Log.Err("Error running pre-workflow hooks %s.", err)
		return err
	}

	ctx.Log.Info("Pre-workflow hooks completed successfully")

	return nil
}

// ErrReviewerGate is returned before executable hooks when configured
// approval or CODEOWNERS requirements are not satisfied.
var ErrReviewerGate = errors.New("reviewer gate failed")

func (w *DefaultPreWorkflowHooksCommandRunner) validateReviewerGate(ctx *command.Context, cmd *CommentCommand, repoDir string) error {
	if cmd == nil || w.ParserValidator == nil || (ctx.API && ctx.Pull.Num <= 0 && ctx.SkipPRRequirements) {
		return nil
	}
	repoCfg := valid.RepoCfg{}
	repoCfgFile := w.GlobalCfg.RepoConfigFile(ctx.Pull.BaseRepo.ID())
	hasRepoCfg, err := w.ParserValidator.HasRepoCfg(repoDir, repoCfgFile)
	if err != nil {
		return fmt.Errorf("%w: reading repository config: %v", ErrReviewerGate, err)
	}
	if hasRepoCfg {
		repoCfg, err = w.ParserValidator.ParseRepoCfg(repoDir, w.GlobalCfg, ctx.Pull.BaseRepo.ID(), ctx.Pull.BaseBranch)
		if err != nil {
			return fmt.Errorf("%w: parsing repository config: %v", ErrReviewerGate, err)
		}
	}
	repoCfg = w.InstanceSelector.Select(repoCfg)
	if cmd.ProjectName != "" {
		repoCfg.Projects = repoCfg.FindProjectsByExactName(cmd.ProjectName)
	} else if cmd.RepoRelDir != "" {
		repoCfg.Projects = repoCfg.FindProjectsByDir(cmd.RepoRelDir)
	}

	var requirements []string
	addRequirements := func(merged valid.MergedProjectCfg) {
		switch cmd.Name {
		case command.Apply:
			requirements = append(requirements, merged.ApplyRequirements...)
		case command.Import:
			requirements = append(requirements, merged.ImportRequirements...)
		default:
			requirements = append(requirements, merged.PlanRequirements...)
		}
	}
	if len(repoCfg.Projects) == 0 {
		addRequirements(w.GlobalCfg.DefaultProjCfg(ctx.Log, ctx.Pull.BaseRepo.ID(), DefaultRepoRelDir, DefaultWorkspace))
	} else {
		for _, project := range repoCfg.Projects {
			addRequirements(w.GlobalCfg.MergeProjectCfg(ctx.Log, ctx.Pull.BaseRepo.ID(), project, repoCfg))
		}
	}
	needsCodeOwners := slices.Contains(requirements, configraw.CodeOwnersRequirement)
	needsStableApprover := slices.Contains(requirements, configraw.ApprovedRequirement) && w.InstanceSelector.Scope != nil && len(w.InstanceSelector.Scope.Approvers) > 0
	if !needsCodeOwners && !needsStableApprover {
		return nil
	}
	approvalStatus, err := w.VCSClient.PullIsApproved(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull)
	if err != nil {
		return fmt.Errorf("%w: fetching approvals: %v", ErrReviewerGate, err)
	}
	ctx.PullRequestStatus.ApprovalStatus = approvalStatus
	handler := DefaultCommandRequirementHandler{VCSClient: w.VCSClient, InstanceScope: w.InstanceSelector.Scope}
	if needsStableApprover && !handler.approvedRequirementSatisfied(command.ProjectContext{Pull: ctx.Pull, PullReqStatus: ctx.PullRequestStatus}) {
		return fmt.Errorf("%w: no current approval from an allowed stable account ID", ErrReviewerGate)
	}
	if needsCodeOwners {
		projectCtx := command.ProjectContext{Pull: ctx.Pull, PullReqStatus: ctx.PullRequestStatus, Log: ctx.Log}
		if err := handler.validateCodeOwners(projectCtx); err != nil {
			return fmt.Errorf("%w: %v", ErrReviewerGate, err)
		}
	}
	return nil
}

func (w *DefaultPreWorkflowHooksCommandRunner) hasOwnedWork(ctx *command.Context, cmd *CommentCommand, repoDir string) (bool, error) {
	if w.ParserValidator == nil || w.ProjectFinder == nil {
		return false, fmt.Errorf("instance preflight is not configured")
	}
	repoCfg := valid.RepoCfg{}
	repoCfgFile := w.GlobalCfg.RepoConfigFile(ctx.Pull.BaseRepo.ID())
	hasRepoCfg, err := w.ParserValidator.HasRepoCfg(repoDir, repoCfgFile)
	if err != nil {
		return false, err
	}
	if hasRepoCfg {
		repoCfg, err = w.ParserValidator.ParseRepoCfg(repoDir, w.GlobalCfg, ctx.Pull.BaseRepo.ID(), ctx.Pull.BaseBranch)
		if err != nil {
			return false, err
		}
	}
	var modifiedFiles []string
	if !(ctx.API && ctx.Pull.Num <= 0) {
		modifiedFiles, err = w.VCSClient.GetModifiedFiles(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull)
		if err != nil {
			return false, err
		}
	}
	moduleInfo, moduleErr := FindModuleProjects(repoDir, w.AutoDetectModuleFiles)
	if moduleErr != nil {
		ctx.Log.Warn("error(s) loading project module dependencies during instance preflight: %s", moduleErr)
	}

	autodiscover := false
	if global := w.GlobalCfg.RepoAutoDiscoverCfg(ctx.Pull.BaseRepo.ID()); global != nil {
		autodiscover = repoCfg.AutoDiscoverEnabled(global.Mode)
	} else if repoCfg.AutoDiscover != nil {
		autodiscover = repoCfg.AutoDiscoverEnabled(repoCfg.AutoDiscover.Mode)
	} else {
		mode := valid.AutoDiscoverMode(w.AutoDiscoverMode)
		if mode == "" {
			mode = valid.AutoDiscoverAutoMode
		}
		autodiscover = repoCfg.AutoDiscoverEnabled(mode)
	}

	for _, modifiedFile := range modifiedFiles {
		if filepath.Clean(modifiedFile) == filepath.Clean(repoCfgFile) && len(w.InstanceSelector.Select(repoCfg).Projects) > 0 {
			return true, nil
		}
	}
	owned, err := w.InstanceSelector.HasOwnedWork(ctx.Log, w.ProjectFinder, modifiedFiles, repoCfg, repoDir, moduleInfo, autodiscover, cmd)
	if err == nil && !owned && cmd.Name == command.Autoplan && moduleErr != nil {
		return false, moduleErr
	}
	return owned, err
}

func (w *DefaultPreWorkflowHooksCommandRunner) HasPreWorkflowHooks(ctx *command.Context) bool {
	return len(w.preWorkflowHooks(ctx)) > 0
}

func (w *DefaultPreWorkflowHooksCommandRunner) preWorkflowHooks(ctx *command.Context) []*valid.WorkflowHook {
	preWorkflowHooks := make([]*valid.WorkflowHook, 0)
	for _, repo := range w.GlobalCfg.Repos {
		if repo.IDMatches(ctx.Pull.BaseRepo.ID()) && len(repo.PreWorkflowHooks) > 0 {
			preWorkflowHooks = append(preWorkflowHooks, repo.PreWorkflowHooks...)
		}
	}
	return preWorkflowHooks
}

func (w *DefaultPreWorkflowHooksCommandRunner) runHooks(
	ctx models.WorkflowHookCommandContext,
	preWorkflowHooks []*valid.WorkflowHook,
	repoDir string,
	suppressVCSStatus bool,
) error {
	for i, hook := range preWorkflowHooks {
		ctx.HookDescription = hook.StepDescription
		if ctx.HookDescription == "" {
			ctx.HookDescription = fmt.Sprintf("Pre workflow hook #%d", i)
		}

		ctx.HookStepName = fmt.Sprintf("pre %s #%d", ctx.CommandName, i)

		ctx.Log.Debug("Processing pre workflow hook '%s', Command '%s', Target commands [%s]",
			ctx.HookDescription, ctx.CommandName, hook.Commands)
		if hook.Commands != "" && !strings.Contains(hook.Commands, ctx.CommandName) {
			ctx.Log.Debug("Skipping pre workflow hook '%s' as command '%s' is not in Commands [%s]",
				ctx.HookDescription, ctx.CommandName, hook.Commands)
			continue
		}

		ctx.Log.Debug("Running pre workflow hook: '%s'", ctx.HookDescription)
		ctx.HookID = uuid.NewString()
		shell := hook.Shell
		if shell == "" {
			ctx.Log.Debug("Setting shell to default: '%s'", shell)
			shell = "sh"
		}
		shellArgs := hook.ShellArgs
		if shellArgs == "" {
			ctx.Log.Debug("Setting shellArgs to default: '%s'", shellArgs)
			shellArgs = "-c"
		}
		url, err := w.Router.GenerateProjectWorkflowHookURL(ctx.HookID)
		if err != nil && !ctx.API {
			return err
		}

		if !suppressVCSStatus {
			if err := w.CommitStatusUpdater.UpdatePreWorkflowHook(ctx.Log, ctx.Pull, models.PendingCommitStatus, ctx.HookDescription, "", url); err != nil {
				ctx.Log.Warn("unable to update pre workflow hook status: %s", err)
				ctx.Log.Info("is api? %v", ctx.API)
				if !ctx.API {
					ctx.Log.Info("is api? %v", ctx.API)
					return err
				}
			}
		}

		_, runtimeDesc, err := w.PreWorkflowHookRunner.Run(ctx, hook.RunCommand, shell, shellArgs, repoDir)

		if err != nil {
			if !suppressVCSStatus {
				if err := w.CommitStatusUpdater.UpdatePreWorkflowHook(ctx.Log, ctx.Pull, models.FailedCommitStatus, ctx.HookDescription, runtimeDesc, url); err != nil {
					ctx.Log.Warn("unable to update pre workflow hook status: %s", err)
				}
			}
			return err
		}

		if !suppressVCSStatus {
			if err := w.CommitStatusUpdater.UpdatePreWorkflowHook(ctx.Log, ctx.Pull, models.SuccessCommitStatus, ctx.HookDescription, runtimeDesc, url); err != nil {
				ctx.Log.Warn("unable to update pre workflow hook status: %s", err)
				if !ctx.API {
					return err
				}
			}
		}
	}

	return nil
}
