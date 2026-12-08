// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/runatlantis/atlantis/server/core/config"
	"github.com/runatlantis/atlantis/server/core/config/raw"
	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/vcs"
)

// ErrInstancePlanRequirements prevents repository-controlled execution when
// the configured native plan requirements could not be verified.
var ErrInstancePlanRequirements = errors.New("instance plan requirements not satisfied")

// InstanceRequirementsGate checks the existing native plan requirements
// before hooks and executable tool discovery.
type InstanceRequirementsGate struct {
	Selector             InstanceProjectSelector
	Parser               *config.ParserValidator
	GlobalCfg            valid.GlobalCfg
	WorkingDir           WorkingDir
	VCSClient            vcs.Client
	IgnoreVCSStatusNames []string
	LivePull             LivePullHeadFetcher
}

func (g *InstanceRequirementsGate) checkHooks(ctx *command.Context, cmd *CommentCommand, repoDir string) error {
	if g == nil || g.Selector.Scope == nil {
		return nil
	}
	if g.Parser == nil {
		return fmt.Errorf("%w: repository config parser unavailable", ErrInstancePlanRequirements)
	}
	repoID := ctx.Pull.BaseRepo.ID()
	file := g.GlobalCfg.RepoConfigFile(repoID)
	hasConfig, err := g.Parser.HasRepoCfg(repoDir, file)
	if err != nil {
		return fmt.Errorf("%w: reading repository config: %w", ErrInstancePlanRequirements, err)
	}
	var cfg valid.RepoCfg
	if hasConfig {
		cfg, err = g.Parser.ParseRepoCfg(repoDir, g.GlobalCfg, repoID, ctx.Pull.BaseBranch)
		if err != nil {
			return fmt.Errorf("%w: parsing repository config: %w", ErrInstancePlanRequirements, err)
		}
	}
	return g.check(ctx, cmd, repoDir, cfg)
}

func (g *InstanceRequirementsGate) check(ctx *command.Context, cmd *CommentCommand, repoDir string, cfg valid.RepoCfg) error {
	repoID := ctx.Pull.BaseRepo.ID()
	cfg = g.Selector.Select(cfg)
	dir := DefaultRepoRelDir
	if cmd != nil {
		if cmd.ProjectName != "" {
			if ctx.ExactProjectNameMatching {
				cfg.Projects = cfg.FindProjectsByExactName(cmd.ProjectName)
			} else {
				cfg.Projects = cfg.FindProjectsByName(cmd.ProjectName)
			}
		}
		if cmd.RepoRelDir != "" {
			dir = cmd.RepoRelDir
			cfg.Projects = cfg.FindProjectsByDir(dir)
		}
	}
	defaults := g.GlobalCfg.DefaultProjCfg(ctx.Log, repoID, dir, DefaultWorkspace).PlanRequirements
	projects := make([]command.ProjectContext, 0, len(cfg.Projects)+1)
	if len(cfg.Projects) == 0 || cmd == nil {
		// Before tool discovery there may also be unlisted projects. Apply
		// repository defaults even when explicit projects are present.
		projects = append(projects, command.ProjectContext{RepoRelDir: dir, PlanRequirements: defaults})
	}
	for _, project := range cfg.Projects {
		merged := g.GlobalCfg.MergeProjectCfg(ctx.Log, repoID, project, cfg)
		requirements := slices.Clone(defaults)
		for _, requirement := range merged.PlanRequirements {
			if !slices.Contains(requirements, requirement) {
				requirements = append(requirements, requirement)
			}
		}
		projects = append(projects, command.ProjectContext{
			RepoRelDir:           project.Dir,
			AutoplanWhenModified: merged.AutoplanWhenModified,
			PlanRequirements:     requirements,
		})
	}

	needsApproval := slices.ContainsFunc(projects, func(p command.ProjectContext) bool {
		return slices.Contains(p.PlanRequirements, raw.ApprovedRequirement)
	})
	needsMergeable := slices.ContainsFunc(projects, func(p command.ProjectContext) bool {
		return slices.Contains(p.PlanRequirements, raw.MergeableRequirement)
	})
	var pullStatus models.PullReqStatus
	if needsApproval || needsMergeable {
		if ctx.Pull.Num <= 0 || ctx.Pull.HeadCommit == "" {
			return fmt.Errorf("%w: a pull request and its head are required", ErrInstancePlanRequirements)
		}
		if g.VCSClient == nil || g.LivePull == nil {
			return fmt.Errorf("%w: native PR state lookup is unavailable", ErrInstancePlanRequirements)
		}
		var err error
		if needsApproval {
			pullStatus.ApprovalStatus, err = g.VCSClient.PullIsApproved(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull)
			if err != nil {
				return fmt.Errorf("%w: fetching approval: %w", ErrInstancePlanRequirements, err)
			}
		}
		if needsMergeable {
			pullStatus.MergeableStatus, err = g.VCSClient.PullIsMergeable(ctx.Log, ctx.Pull.BaseRepo, ctx.Pull, g.Selector.Scope.StatusName, g.IgnoreVCSStatusNames)
			if err != nil {
				return fmt.Errorf("%w: fetching mergeability: %w", ErrInstancePlanRequirements, err)
			}
		}
		live, err := g.LivePull.GetLivePullIdentity(command.ProjectContext{Pull: ctx.Pull, BaseRepo: ctx.Pull.BaseRepo, Log: ctx.Log})
		if err != nil {
			return fmt.Errorf("%w: verifying the pull request head: %w", ErrInstancePlanRequirements, err)
		}
		if !sameInstancePRHead(ctx.Pull, live) || live.State != models.OpenPullState || live.BaseBranch != ctx.Pull.BaseBranch {
			return fmt.Errorf("%w: pull request changed during preflight", ErrInstancePlanRequirements)
		}
	}
	handler := DefaultCommandRequirementHandler{WorkingDir: g.WorkingDir}
	for _, project := range projects {
		if g.WorkingDir == nil && slices.Contains(project.PlanRequirements, raw.UnDivergedRequirement) {
			return fmt.Errorf("%w: divergence check unavailable", ErrInstancePlanRequirements)
		}
		project.Log, project.Pull, project.PullReqStatus = ctx.Log, ctx.Pull, pullStatus
		failure, err := handler.ValidatePlanProject(repoDir, project)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInstancePlanRequirements, err)
		}
		if failure != "" {
			return fmt.Errorf("%w: %s", ErrInstancePlanRequirements, failure)
		}
	}
	return nil
}

func sameInstancePRHead(pull, live models.PullRequest) bool {
	if strings.EqualFold(pull.HeadCommit, live.HeadCommit) {
		return live.HeadCommit != ""
	}
	if pull.BaseRepo.VCSHost.Type != models.BitbucketCloud || !looksLikeCommitSHA(pull.HeadCommit) || !looksLikeCommitSHA(live.HeadCommit) {
		return false
	}
	short, full := strings.ToLower(pull.HeadCommit), strings.ToLower(live.HeadCommit)
	if len(short) > len(full) {
		short, full = full, short
	}
	// Bitbucket Cloud uses 12-character PR hashes in some responses.
	return len(short) == 12 && strings.HasPrefix(full, short)
}
