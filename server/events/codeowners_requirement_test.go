// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"strings"
	"testing"

	. "github.com/petergtz/pegomock/v4"
	"github.com/runatlantis/atlantis/server/core/config/raw"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/models/testdata"
	vcsmocks "github.com/runatlantis/atlantis/server/events/vcs/mocks"
	"github.com/runatlantis/atlantis/server/logging"
)

func TestEvaluateCodeOwnersStableFreshApprovals(t *testing.T) {
	content := []byte("envs/prod/** @alice @acme/prod\n")
	tests := []struct {
		name      string
		files     []string
		approvals []models.PullApproval
		author    string
		wantErr   bool
	}{
		{name: "stable user", files: []string{"envs/prod/main.tf"}, approvals: []models.PullApproval{{AccountID: "42", Username: "alice", HeadCommit: "head"}}},
		{name: "team", files: []string{"envs/prod/main.tf"}, approvals: []models.PullApproval{{AccountID: "7", Username: "bob", HeadCommit: "head", Teams: []string{"acme/prod"}}}},
		{name: "unmatched", files: []string{"README.md"}},
		{name: "author excluded", files: []string{"envs/prod/main.tf"}, author: "alice", approvals: []models.PullApproval{{AccountID: "42", Username: "alice", HeadCommit: "head"}}, wantErr: true},
		{name: "missing stable id", files: []string{"envs/prod/main.tf"}, approvals: []models.PullApproval{{Username: "alice", HeadCommit: "head"}}, wantErr: true},
		{name: "stale", files: []string{"envs/prod/main.tf"}, approvals: []models.PullApproval{{AccountID: "42", Username: "alice", HeadCommit: "old"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := events.EvaluateCodeOwners(content, tt.files, tt.approvals, tt.author, "head")
			if (err != nil) != tt.wantErr {
				t.Fatalf("EvaluateCodeOwners() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestCodeOwnersRequirementFailsClosedForMissingFileAndProviderError(t *testing.T) {
	for _, tt := range []struct {
		name      string
		fileError error
		want      string
	}{
		{name: "missing", want: "no CODEOWNERS"},
		{name: "provider error", fileError: errors.New("provider unavailable"), want: "provider unavailable"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			RegisterMockTestingT(t)
			client := vcsmocks.NewMockClient()
			pull := testdata.Pull
			pull.BaseRepo = testdata.GithubRepo
			pull.BaseBranch = "main"
			pull.HeadCommit = "head"
			When(client.GetModifiedFiles(Any[logging.SimpleLogging](), Eq(testdata.GithubRepo), Eq(pull))).ThenReturn([]string{"envs/prod/main.tf"}, nil)
			When(client.GetFileContent(Any[logging.SimpleLogging](), Eq(testdata.GithubRepo), Eq("main"), Any[string]())).ThenReturn(false, nil, tt.fileError)
			handler := events.DefaultCommandRequirementHandler{VCSClient: client}
			failure, err := handler.ValidatePlanProject("", command.ProjectContext{
				Pull: pull, Log: logging.NewNoopLogger(t), PlanRequirements: []string{raw.CodeOwnersRequirement},
			})
			if err != nil || !strings.Contains(failure, tt.want) {
				t.Fatalf("ValidatePlanProject() = %q, %v; want %q", failure, err, tt.want)
			}
		})
	}
}

func TestEvaluateCodeOwnersRejectsMalformedFile(t *testing.T) {
	if err := events.EvaluateCodeOwners([]byte("envs/prod/**"), []string{"envs/prod/main.tf"}, nil, "", "head"); err == nil {
		t.Fatal("EvaluateCodeOwners() expected malformed CODEOWNERS error")
	}
}
