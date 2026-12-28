// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"fmt"
	"slices"

	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events/command"
)

// TargetRefusedError means a command names a directory or project this
// instance doesn't own in federation mode. Nothing ran, and no commit status
// changes because of it.
type TargetRefusedError struct {
	Reason string
	// Unknown is true if no instance has the target, rather than another one.
	Unknown bool
}

func (e *TargetRefusedError) Error() string { return e.Reason }

// noProjectNamedError means no project in the repo config has the name given
// with -p.
type noProjectNamedError struct{ reason string }

func (e *noProjectNamedError) Error() string { return e.reason }

// markCommandRefused records that err refuses the command's target, so that
// the command stops and the refusal can be posted as its only reply.
func markCommandRefused(ctx *command.Context, err error) bool {
	var refused *TargetRefusedError
	if !errors.As(err, &refused) {
		return false
	}
	ctx.Log.Info("refusing command: %s", refused)
	ctx.CommandSkipped = true
	ctx.CommandRefusal = refused.Error()
	ctx.CommandRefusedByAll = refused.Unknown
	return true
}

// owns reports whether this server may act on dir: always, unless it's an
// instance in federation mode and another instance owns dir.
func (p *DefaultProjectCommandBuilder) owns(dir string) bool {
	return p.Federation == nil || p.Federation.Owns(dir)
}

// refuseDir returns an error unless this server may act on dir.
func (p *DefaultProjectCommandBuilder) refuseDir(dir string) error {
	if p.owns(dir) {
		return nil
	}
	owner, ok := p.Federation.Map.Owner(dir)
	if !ok {
		return &TargetRefusedError{Unknown: true, Reason: fmt.Sprintf("dir %q is not in the repository", dir)}
	}
	return &TargetRefusedError{Reason: fmt.Sprintf("dir %q belongs to instance %q, not to %q", dir, owner, p.Federation.Instance.Name)}
}

// refuseTarget returns an error if cmd names a directory another instance
// owns. Projects given by name are only known from the repo config, and dir
// patterns can match several, so ownedProjects checks those later.
func (p *DefaultProjectCommandBuilder) refuseTarget(cmd *CommentCommand) error {
	if cmd.ProjectName != "" || valid.ContainsDirGlobPattern(cmd.RepoRelDir) {
		return nil
	}
	if cmd.RepoRelDir == "" {
		return p.refuseDir(DefaultRepoRelDir)
	}
	return p.refuseDir(cmd.RepoRelDir)
}

// refuseUnknownProject turns the error for a project name nobody configured
// into a refusal in federation mode, and returns any other error unchanged.
func (p *DefaultProjectCommandBuilder) refuseUnknownProject(projectName string, err error) error {
	var unknown *noProjectNamedError
	if p.Federation == nil || !errors.As(err, &unknown) {
		return err
	}
	return &TargetRefusedError{Unknown: true, Reason: fmt.Sprintf("instance not found: no instance owns a project named %q", projectName)}
}

// ownedProjects returns the projects this server may act on. It's an error if
// projects were found and other instances own all of them.
func (p *DefaultProjectCommandBuilder) ownedProjects(projects []valid.Project) ([]valid.Project, error) {
	if p.Federation == nil || len(projects) == 0 {
		return projects, nil
	}
	owned := p.withoutUnowned(projects)
	if len(owned) == 0 {
		return nil, p.refuseDir(projects[0].Dir)
	}
	return owned, nil
}

// withoutUnowned drops the projects other instances own.
func (p *DefaultProjectCommandBuilder) withoutUnowned(projects []valid.Project) []valid.Project {
	if p.Federation == nil {
		return projects
	}
	return slices.DeleteFunc(slices.Clone(projects), func(project valid.Project) bool { return !p.owns(project.Dir) })
}

// checkPlansOwned returns an error if a pending plan is for a directory that
// went to another instance after it was planned.
func (p *DefaultProjectCommandBuilder) checkPlansOwned(plans []PendingPlan) error {
	for _, plan := range plans {
		if err := p.refuseDir(plan.RepoRelDir); err != nil {
			// Not a refusal of the command: this plan is in the way until
			// someone discards it.
			return fmt.Errorf("found a plan this instance can't use: %s; comment `%s unlock` to discard this instance's plans, then plan again", err, p.Federation.Instance.Command)
		}
	}
	return nil
}
