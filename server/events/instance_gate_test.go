// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-github/v88/github"
	. "github.com/petergtz/pegomock/v4"
	"go.uber.org/mock/gomock"

	"github.com/runatlantis/atlantis/server/core/federation"
	"github.com/runatlantis/atlantis/server/core/kube/kubedb/kubedbtest"
	lockmocks "github.com/runatlantis/atlantis/server/core/locking/mocks"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/mocks"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/models/testdata"
	vcsmocks "github.com/runatlantis/atlantis/server/events/vcs/mocks"
	"github.com/runatlantis/atlantis/server/logging"
	"github.com/runatlantis/atlantis/server/metrics/metricstest"
	. "github.com/runatlantis/atlantis/testing"
)

const gateMap = `
default_instance: default
instances:
  gcp: { owned_dirs: ['^gcp/'], bot: atlantis-gcp, vcs_status_name: tf-gcp }
  aws: { owned_dirs: ['^aws/'], user: Atlantis-AWS }
  default: { bot: atlantis-default }
`

type fakeInstanceStatuses struct {
	statuses  map[string]models.ReportedStatus
	statusErr error
	// merged are the answers of successive PullIsMerged calls.
	merged []bool
	commit string
	// calls, if set, records the calls in order.
	calls *[]string
	// mergedErr is returned by PullIsMerged.
	mergedErr error
}

func (f *fakeInstanceStatuses) called(name string) {
	if f.calls != nil {
		*f.calls = append(*f.calls, name)
	}
}

func (f *fakeInstanceStatuses) LatestStatuses(_ logging.SimpleLogging, _ models.Repo, commit string, contexts []string) (map[string]models.ReportedStatus, error) {
	f.called("read statuses")
	f.commit = commit
	found := map[string]models.ReportedStatus{}
	for context, status := range f.statuses {
		if slices.Contains(contexts, context) {
			found[context] = status
		}
	}
	return found, f.statusErr
}

func (f *fakeInstanceStatuses) PullIsMerged(logging.SimpleLogging, models.PullRequest) (bool, error) {
	f.called("read merged")
	if len(f.merged) == 0 {
		return false, f.mergedErr
	}
	merged := f.merged[0]
	f.merged = f.merged[1:]
	return merged, nil
}

// allDone returns the statuses of an installation where every instance is done.
func allDone() *fakeInstanceStatuses {
	statuses := map[string]models.ReportedStatus{}
	for name, bot := range map[string]string{"tf-gcp": "atlantis-gcp[bot]", "atlantis-aws": "atlantis-aws", "atlantis-default": "atlantis-default[bot]"} {
		for _, cmd := range []string{"plan", "policy_check", "apply"} {
			statuses[name+"/"+cmd] = models.ReportedStatus{Success: true, Creator: bot}
		}
	}
	return &fakeInstanceStatuses{statuses: statuses}
}

func newGate(t *testing.T, client events.InstanceStatusClient) *events.InstanceGate {
	t.Helper()
	installation, err := federation.Parse([]byte(gateMap))
	Ok(t, err)
	return &events.InstanceGate{Client: client, Map: installation}
}

func TestInstanceGate_NotDone(t *testing.T) {
	logger := logging.NewNoopLogger(t)
	pull := models.PullRequest{HeadCommit: "abc"}
	for name, c := range map[string]struct {
		change func(map[string]models.ReportedStatus)
		exp    string
	}{
		"all done": {func(map[string]models.ReportedStatus) {}, ""},
		"other case": {func(s map[string]models.ReportedStatus) {
			s["tf-gcp/plan"] = models.ReportedStatus{Success: true, Creator: "Atlantis-GCP[bot]"}
		}, ""},
		"missing": {func(s map[string]models.ReportedStatus) { delete(s, "tf-gcp/policy_check") }, `instance "gcp" hasn't set status "tf-gcp/policy_check"`},
		"pending": {func(s map[string]models.ReportedStatus) {
			s["tf-gcp/apply"] = models.ReportedStatus{Creator: "atlantis-gcp[bot]"}
		}, `status "tf-gcp/apply" of instance "gcp" isn't successful`},
		"other bot": {func(s map[string]models.ReportedStatus) {
			s["tf-gcp/apply"] = models.ReportedStatus{Success: true, Creator: "atlantis-default[bot]"}
		}, `was set by "atlantis-default[bot]"`},
		"other case, user": {func(s map[string]models.ReportedStatus) {
			s["atlantis-aws/plan"] = models.ReportedStatus{Success: true, Creator: "Atlantis-AWS"}
		}, ""},
		"app named like the user": {func(s map[string]models.ReportedStatus) {
			s["atlantis-aws/plan"] = models.ReportedStatus{Success: true, Creator: "atlantis-aws[bot]"}
		}, `was set by "atlantis-aws[bot]"`},
		"user named like the bot": {func(s map[string]models.ReportedStatus) {
			s["tf-gcp/apply"] = models.ReportedStatus{Success: true, Creator: "atlantis-gcp"}
		}, `was set by "atlantis-gcp"`},
	} {
		t.Run(name, func(t *testing.T) {
			client := allDone()
			c.change(client.statuses)
			reason, err := newGate(t, client).NotDone(logger, pull)
			Ok(t, err)
			Assert(t, reason == c.exp || c.exp != "" && strings.Contains(reason, c.exp), "expected %q, got %q", c.exp, reason)
			Equals(t, "abc", client.commit)
		})
	}

	_, err := newGate(t, allDone()).NotDone(logger, models.PullRequest{})
	ErrContains(t, "no head commit", err)
	_, err = newGate(t, &fakeInstanceStatuses{statusErr: errors.New("forbidden")}).NotDone(logger, pull)
	ErrContains(t, "forbidden", err)
}

func TestApplyWithAutoMerge_WaitsForAllInstances(t *testing.T) {
	pending := allDone()
	pending.statuses["tf-gcp/apply"] = models.ReportedStatus{Creator: "atlantis-gcp[bot]"}
	unreadable := allDone()
	unreadable.statusErr = errors.New("forbidden")
	mergedBefore := allDone()
	mergedBefore.merged = []bool{true}
	mergedMeanwhile := allDone()
	mergedMeanwhile.merged = []bool{false, true}
	mergeRefused := allDone()

	for name, c := range map[string]struct {
		client   *fakeInstanceStatuses
		mergeErr error
		merges   int
		comments int
	}{
		"all done":                    {client: allDone(), merges: 1, comments: 2},
		"another isn't done":          {client: pending, comments: 1},
		"statuses unreadable":         {client: unreadable, comments: 1},
		"already merged":              {client: mergedBefore, comments: 1},
		"merged by another meanwhile": {client: mergedMeanwhile, mergeErr: errors.New("405"), merges: 1, comments: 1},
		"merge refused":               {client: mergeRefused, mergeErr: errors.New("405"), merges: 1, comments: 2},
	} {
		t.Run(name, func(t *testing.T) {
			vcsClient, modelPull := setupApplyWithAutoMerge(t)
			modelPull.HeadCommit = "abc"
			When(eventParsing.ParseGithubPull(Any[logging.SimpleLogging](), Any[*github.PullRequest]())).ThenReturn(modelPull, modelPull.BaseRepo, testdata.GithubRepo, nil)
			_, err := dbUpdater.Database.UpdatePullWithResults(modelPull, nil)
			Ok(t, err)
			autoMerger.Instances = newGate(t, c.client)
			When(vcsClient.MergePull(Any[logging.SimpleLogging](), Any[models.PullRequest](), Any[models.PullRequestOptions]())).ThenReturn(c.mergeErr)

			ch.RunCommentCommand(testdata.GithubRepo, &testdata.GithubRepo, nil, testdata.User, testdata.Pull.Num, &events.CommentCommand{Name: command.Apply})

			calls := vcsClient.VerifyWasCalled(Times(c.merges)).MergePull(Any[logging.SimpleLogging](), Any[models.PullRequest](), Any[models.PullRequestOptions]())
			if c.merges > 0 {
				_, pull, options := calls.GetCapturedArguments()
				Assert(t, pull.HeadCommit != "" && options.HeadCommit == pull.HeadCommit, "must merge only the commit that was checked, got %q", options.HeadCommit)
			}
			vcsClient.VerifyWasCalled(Times(c.comments)).CreateComment(Any[logging.SimpleLogging](), Any[models.Repo](), Any[int](), Any[string](), Any[string]())
		})
	}
}

// Another instance can start a command at any time, so the statuses must be read
// right before the merge.
func TestAutomerge_ReadsStatusesLast(t *testing.T) {
	vcsClient, modelPull := setupApplyWithAutoMerge(t)
	modelPull.HeadCommit = "abc"
	When(eventParsing.ParseGithubPull(Any[logging.SimpleLogging](), Any[*github.PullRequest]())).ThenReturn(modelPull, modelPull.BaseRepo, testdata.GithubRepo, nil)
	_, err := dbUpdater.Database.UpdatePullWithResults(modelPull, nil)
	Ok(t, err)
	var calls []string
	client := allDone()
	client.calls = &calls
	autoMerger.Instances = newGate(t, client)
	When(vcsClient.MergePull(Any[logging.SimpleLogging](), Any[models.PullRequest](), Any[models.PullRequestOptions]())).
		Then(func([]Param) ReturnValues { calls = append(calls, "merge"); return ReturnValues{nil} })
	When(vcsClient.CreateComment(Any[logging.SimpleLogging](), Any[models.Repo](), Any[int](), Any[string](), Any[string]())).
		Then(func([]Param) ReturnValues { calls = append(calls, "comment"); return ReturnValues{nil} })

	ch.RunCommentCommand(testdata.GithubRepo, &testdata.GithubRepo, nil, testdata.User, testdata.Pull.Num, &events.CommentCommand{Name: command.Apply})

	Equals(t, []string{"comment", "read merged", "read statuses", "merge", "comment"}, calls)
}

// recordStatuses returns the combined statuses in the order they're set, like
// "apply pending".
func recordStatuses() *[]string {
	var set []string
	record := func(status Param, name Param) {
		set = append(set, name.(command.Name).String()+" "+status.(models.CommitStatus).String())
	}
	When(commitUpdater.UpdateCombined(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Any[models.CommitStatus](), Any[command.Name]())).
		Then(func(args []Param) ReturnValues { record(args[3], args[4]); return ReturnValues{nil} })
	When(commitUpdater.UpdateCombinedCount(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Any[models.CommitStatus](), Any[command.Name](), Any[models.ProjectCounts]())).
		Then(func(args []Param) ReturnValues { record(args[3], args[4]); return ReturnValues{nil} })
	return &set
}

// An earlier commit status must never make a new plan look done: a successful
// plan status comes only after the apply and policy check statuses are reset.
func TestPlanCommandRunner_FederationModeStatuses(t *testing.T) {
	changes := command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add, 0 to change, 0 to destroy."}}
	noChanges := command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "No changes. Your infrastructure matches the configuration."}}
	failed := command.ProjectCommandOutput{Error: errors.New("plan failed")}

	for name, c := range map[string]struct {
		federation bool
		output     *command.ProjectCommandOutput
		policies   bool
		exp        []string
	}{
		"changes":              {true, &changes, false, []string{"plan pending", "apply pending", "plan success", "policy_check success"}},
		"changes, policies":    {true, &changes, true, []string{"plan pending", "policy_check pending", "apply pending", "plan success", "policy_check pending", "policy_check success"}},
		"no changes":           {true, &noChanges, false, []string{"plan pending", "apply success", "plan success", "policy_check success"}},
		"failed":               {true, &failed, false, []string{"plan pending", "apply pending", "plan failed"}},
		"owns nothing":         {true, nil, false, []string{"plan success", "policy_check success", "apply success"}},
		"no federation":        {false, &changes, false, []string{"plan pending", "plan success"}},
		"no federation, no-op": {false, &noChanges, false, []string{"plan pending", "plan success", "apply success"}},
	} {
		t.Run(name, func(t *testing.T) {
			setup(t)
			planCommandRunner.FederationMode = c.federation
			logger := logging.NewNoopLogger(t)
			ctx := &command.Context{
				User:     testdata.User,
				Log:      logger,
				Scope:    metricstest.NewLoggingScope(t, logger, "atlantis"),
				Pull:     models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num, HeadCommit: "abc"},
				HeadRepo: testdata.GithubRepo,
				Trigger:  command.AutoTrigger,
			}
			var projects []command.ProjectContext
			if c.output != nil {
				plan := command.ProjectContext{CommandName: command.Plan, RepoRelDir: "gcp", Workspace: "default"}
				projects = append(projects, plan)
				When(projectCommandRunner.Plan(plan)).ThenReturn(*c.output)
			}
			if c.policies {
				check := command.ProjectContext{CommandName: command.PolicyCheck, RepoRelDir: "gcp", Workspace: "default"}
				projects = append(projects, check)
				When(projectCommandRunner.PolicyCheck(check)).ThenReturn(command.ProjectCommandOutput{PolicyCheckResults: &models.PolicyCheckResults{}})
			}
			When(projectCommandBuilder.BuildAutoplanCommands(ctx)).ThenReturn(projects, nil)
			set := recordStatuses()

			planCommandRunner.Run(ctx, nil)
			Equals(t, c.exp, *set)
		})
	}
}

// Discarding a plan that had no changes must take back the successful apply
// status, because the project isn't done any more.
func TestDiscardedPlans_ResetApplyStatus(t *testing.T) {
	logger := logging.NewNoopLogger(t)
	noChanges := command.ProjectResult{
		Command:              command.Plan,
		RepoRelDir:           "gcp",
		Workspace:            events.DefaultWorkspace,
		ProjectCommandOutput: command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "No changes. Your infrastructure matches the configuration."}},
	}
	for name, federationMode := range map[string]bool{"federation": true, "no federation": false} {
		t.Run(name, func(t *testing.T) {
			setup(t)
			set := recordStatuses()
			exp := []string{}
			if federationMode {
				dbUpdater.ApplyStatusGuard = &events.ApplyStatusGuard{Updater: commitUpdater, Database: dbUpdater.Database}
				exp = []string{"apply pending", "apply pending"}
			}
			pull := models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num, HeadCommit: "abc"}
			_, err := dbUpdater.Database.UpdatePullWithResults(pull, []command.ProjectResult{noChanges})
			Ok(t, err)
			ctx := &command.Context{User: testdata.User, Log: logger, Scope: metricstest.NewLoggingScope(t, logger, "atlantis"), Pull: pull, HeadRepo: testdata.GithubRepo, Trigger: command.CommentTrigger}
			cmd := &events.CommentCommand{Name: command.Import}
			project := command.ProjectContext{CommandName: command.Import, RepoRelDir: "gcp", Workspace: events.DefaultWorkspace, BaseRepo: testdata.GithubRepo, Pull: pull}
			When(projectCommandBuilder.BuildImportCommands(ctx, cmd)).ThenReturn([]command.ProjectContext{project}, nil)
			When(projectCommandRunner.Import(project)).ThenReturn(command.ProjectCommandOutput{ImportSuccess: &models.ImportSuccess{}})

			importCommandRunner.Run(ctx, cmd)
			Equals(t, exp, append([]string{}, *set...))
		})
	}

	t.Run("unlock", func(t *testing.T) {
		setup(t)
		set := recordStatuses()
		db := kubedbtest.New(t)
		t.Cleanup(func() { db.Close() })
		pull := models.PullRequest{BaseRepo: testdata.GithubRepo, Num: testdata.Pull.Num, HeadCommit: "abc"}
		_, err := db.UpdatePullWithResults(pull, []command.ProjectResult{noChanges})
		Ok(t, err)
		lock := models.ProjectLock{Pull: pull, Workspace: events.DefaultWorkspace, Project: models.Project{Path: "gcp", RepoFullName: pull.BaseRepo.FullName}}
		locker := lockmocks.NewMockLocker(gomock.NewController(t))
		expectPullLocks(locker, lock)
		dlc := events.DefaultDeleteLockCommand{Locker: locker, WorkingDir: mocks.NewMockWorkingDir(), Database: db, ApplyStatusGuard: &events.ApplyStatusGuard{Updater: commitUpdater, Database: db}}

		_, err = dlc.DeleteLocksByPull(logger, pull.BaseRepo, pull.Num)
		Ok(t, err)
		Equals(t, []string{"apply pending", "apply pending"}, *set)
	})
}

func TestUpdateCombinedCount_NothingToDoForInstance(t *testing.T) {
	RegisterMockTestingT(t)
	for instance, exp := range map[string]string{"": "0/0 projects applied successfully.", "gcp": `Nothing to do for instance "gcp".`} {
		client := vcsmocks.NewMockClient()
		updater := events.DefaultCommitStatusUpdater{Client: client, StatusName: "tf-gcp", Instance: instance}
		Ok(t, updater.UpdateCombinedCount(logging.NewNoopLogger(t), models.Repo{}, models.PullRequest{}, models.SuccessCommitStatus, command.Apply, models.ProjectCounts{}))
		client.VerifyWasCalledOnce().UpdateStatus(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Eq(models.SuccessCommitStatus), Eq("tf-gcp/apply"), Eq(exp), Eq(""))
	}
}
