// Copyright 2025 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/go-version"
	. "github.com/petergtz/pegomock/v4"
	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/core/runtime/cache/mocks"
	runtime_models "github.com/runatlantis/atlantis/server/core/runtime/models"
	models_mocks "github.com/runatlantis/atlantis/server/core/runtime/models/mocks"
	conftest_mocks "github.com/runatlantis/atlantis/server/core/runtime/policy/mocks"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/logging"
	. "github.com/runatlantis/atlantis/testing"
)

func TestConfTestVersionDownloader(t *testing.T) {

	version, _ := version.NewVersion("0.25.0")
	destPath := "some/path"
	platform := getPlatform()
	fullURL := fmt.Sprintf("https://github.com/open-policy-agent/conftest/releases/download/v0.25.0/conftest_0.25.0_%s.tar.gz?checksum=file:https://github.com/open-policy-agent/conftest/releases/download/v0.25.0/checksums.txt", platform)

	RegisterMockTestingT(t)

	mockDownloader := conftest_mocks.NewMockDownloader()

	subject := ConfTestVersionDownloader{
		downloader: mockDownloader,
	}

	t.Run("success", func(t *testing.T) {

		binPath, err := subject.downloadConfTestVersion(version, destPath)

		mockDownloader.VerifyWasCalledOnce().GetAny(Eq(destPath), Eq(fullURL))

		Ok(t, err)

		Assert(t, binPath.Resolve() == filepath.Join(destPath, "conftest"), "expected binpath")
	})

	t.Run("error", func(t *testing.T) {

		When(mockDownloader.GetAny(Eq(destPath), Eq(fullURL))).ThenReturn(errors.New("err"))
		_, err := subject.downloadConfTestVersion(version, destPath)

		Assert(t, err != nil, "err is expected")
	})
}

func TestEnsureExecutorVersion(t *testing.T) {

	defaultVersion, _ := version.NewVersion("1.0")
	expectedPath := "some/path"

	RegisterMockTestingT(t)

	mockCache := mocks.NewMockExecutionVersionCache()
	mockExec := models_mocks.NewMockExec()
	log := logging.NewNoopLogger(t)

	t.Run("no specified version or default version without conftest command", func(t *testing.T) {
		subject := &ConfTestExecutorWorkflow{
			VersionCache: mockCache,
			Exec:         mockExec,
		}

		When(mockExec.LookPath(Any[string]())).ThenReturn("", errors.New("not found"))
		_, err := subject.EnsureExecutorVersion(log, nil)

		Assert(t, err != nil, "expected error finding version")
	})

	t.Run("no specified version or default version with conftest command", func(t *testing.T) {
		subject := &ConfTestExecutorWorkflow{
			VersionCache: mockCache,
			Exec:         mockExec,
		}
		When(mockExec.LookPath(Any[string]())).ThenReturn(expectedPath, nil)
		path, err := subject.EnsureExecutorVersion(log, nil)
		Ok(t, err)
		Assert(t, path == expectedPath, "path is expected")
	})

	t.Run("use default version", func(t *testing.T) {
		subject := &ConfTestExecutorWorkflow{
			VersionCache:           mockCache,
			DefaultConftestVersion: defaultVersion,
		}

		When(mockCache.Get(defaultVersion)).ThenReturn(expectedPath, nil)

		path, err := subject.EnsureExecutorVersion(log, nil)

		Ok(t, err)

		Assert(t, path == expectedPath, "path is expected")
	})

	t.Run("use specified version", func(t *testing.T) {
		subject := &ConfTestExecutorWorkflow{
			VersionCache:           mockCache,
			DefaultConftestVersion: defaultVersion,
		}

		versionInput, _ := version.NewVersion("2.0")

		When(mockCache.Get(versionInput)).ThenReturn(expectedPath, nil)

		path, err := subject.EnsureExecutorVersion(log, versionInput)

		Ok(t, err)

		Assert(t, path == expectedPath, "path is expected")
	})

	t.Run("cache error", func(t *testing.T) {
		subject := &ConfTestExecutorWorkflow{
			VersionCache:           mockCache,
			DefaultConftestVersion: defaultVersion,
		}

		versionInput, _ := version.NewVersion("2.0")

		When(mockCache.Get(versionInput)).ThenReturn(expectedPath, errors.New("some err"))

		_, err := subject.EnsureExecutorVersion(log, versionInput)

		Assert(t, err != nil, "path is expected")
	})
}

func TestRun(t *testing.T) {

	RegisterMockTestingT(t)
	mockResolver := conftest_mocks.NewMockSourceResolver()
	mockExec := models_mocks.NewMockExec()

	subject := &ConfTestExecutorWorkflow{
		SourceResolver: mockResolver,
		Exec:           mockExec,
	}
	log := logging.NewNoopLogger(t)

	policySetName1 := "policy1"
	policySetPath1 := "/some/path"
	localPolicySetPath1 := "/tmp/some/path"

	policySetName2 := "policy2"
	policySetPath2 := "/some/path2"
	localPolicySetPath2 := "/tmp/some/path2"
	executablePath := "/usr/bin/conftest"
	envs := map[string]string{
		"key": "val",
	}
	workdir := t.TempDir()

	policySet1 := valid.PolicySet{
		Source:          valid.LocalPolicySet,
		Path:            policySetPath1,
		Name:            policySetName1,
		PolicyItemRegex: valid.DefaultPolicyItemRegex,
	}

	policySet2 := valid.PolicySet{
		Source:          valid.LocalPolicySet,
		Path:            policySetPath2,
		Name:            policySetName2,
		PolicyItemRegex: valid.DefaultPolicyItemRegex,
	}

	ctx := command.ProjectContext{
		PolicySets: valid.PolicySets{
			PolicySets:      []valid.PolicySet{policySet1, policySet2},
			PolicyItemRegex: valid.DefaultPolicyItemRegex,
		},
		ProjectName: "testproj",
		Workspace:   "default",
		Log:         log,
	}

	t.Run("success", func(t *testing.T) {
		var extraArgs []string

		expectedOutput := "Success"
		h := models.HashPolicyItem("Success")
		expectedResult := fmt.Sprintf(`[{"PolicySetName":"policy1","PolicyOutput":"Success","Passed":true,"ReqApprovalCount":0,"Approvals":null,"Hashes":["%s"],"PolicyItemRegex":"(?s).+"},{"PolicySetName":"policy2","PolicyOutput":"Success","Passed":true,"ReqApprovalCount":0,"Approvals":null,"Hashes":["%s"],"PolicyItemRegex":"(?s).+"}]`, h, h)

		expectedArgsPolicy1 := []string{executablePath, "test", "-p", localPolicySetPath1, filepath.Join(workdir, "testproj-default.json"), "--no-color"}
		expectedArgsPolicy2 := []string{executablePath, "test", "-p", localPolicySetPath2, filepath.Join(workdir, "testproj-default.json"), "--no-color"}

		When(mockResolver.Resolve(policySet1)).ThenReturn(localPolicySetPath1, nil)
		When(mockResolver.Resolve(policySet2)).ThenReturn(localPolicySetPath2, nil)

		When(mockExec.CombinedOutput(expectedArgsPolicy1, envs, workdir)).ThenReturn(expectedOutput, nil)
		When(mockExec.CombinedOutput(expectedArgsPolicy2, envs, workdir)).ThenReturn(expectedOutput, nil)

		result, err := subject.Run(ctx, executablePath, envs, workdir, extraArgs)

		Ok(t, errors.Unwrap(err))

		Assert(t, result == expectedResult, "result is expected")

	})

	t.Run("success extra args", func(t *testing.T) {
		extraArgs := []string{"--all-namespaces"}

		expectedOutput := "Success"
		h := models.HashPolicyItem("Success")
		expectedResult := fmt.Sprintf(`[{"PolicySetName":"policy1","PolicyOutput":"Success","Passed":true,"ReqApprovalCount":0,"Approvals":null,"Hashes":["%s"],"PolicyItemRegex":"(?s).+"},{"PolicySetName":"policy2","PolicyOutput":"Success","Passed":true,"ReqApprovalCount":0,"Approvals":null,"Hashes":["%s"],"PolicyItemRegex":"(?s).+"}]`, h, h)

		expectedArgsPolicy1 := []string{executablePath, "test", "-p", localPolicySetPath1, filepath.Join(workdir, "testproj-default.json"), "--no-color", "--all-namespaces"}
		expectedArgsPolicy2 := []string{executablePath, "test", "-p", localPolicySetPath2, filepath.Join(workdir, "testproj-default.json"), "--no-color", "--all-namespaces"}

		When(mockResolver.Resolve(policySet1)).ThenReturn(localPolicySetPath1, nil)
		When(mockResolver.Resolve(policySet2)).ThenReturn(localPolicySetPath2, nil)

		When(mockExec.CombinedOutput(expectedArgsPolicy1, envs, workdir)).ThenReturn(expectedOutput, nil)
		When(mockExec.CombinedOutput(expectedArgsPolicy2, envs, workdir)).ThenReturn(expectedOutput, nil)

		result, err := subject.Run(ctx, executablePath, envs, workdir, extraArgs)

		Ok(t, errors.Unwrap(err))

		Assert(t, result == expectedResult, "result is expected")

	})

	t.Run("error resolving one policy source", func(t *testing.T) {
		var extraArgs []string

		expectedOutput := "Success"

		expectedArgsPolicy1 := []string{executablePath, "test", "-p", localPolicySetPath1, filepath.Join(workdir, "testproj-default.json"), "--no-color"}
		expectedArgsPolicy2 := []string{executablePath, "test", "-p", localPolicySetPath2, filepath.Join(workdir, "testproj-default.json"), "--no-color"}

		When(mockResolver.Resolve(policySet1)).ThenReturn(localPolicySetPath1, nil)
		When(mockResolver.Resolve(policySet2)).ThenReturn("", errors.New("err"))

		When(mockExec.CombinedOutput(expectedArgsPolicy1, envs, workdir)).ThenReturn(expectedOutput, nil)
		When(mockExec.CombinedOutput(expectedArgsPolicy2, envs, workdir)).ThenReturn(expectedOutput, nil)

		result, err := subject.Run(ctx, executablePath, envs, workdir, extraArgs)

		ErrEquals(t, "policy_set: policy2: resolving source: err", err)
		Assert(t, !errors.Is(err, models.ErrPoliciesFailed), "must not be approvable")
		Equals(t, "", result)

	})

	t.Run("error resolving both policy sources", func(t *testing.T) {
		var extraArgs []string

		expectedResult := ""
		expectedArgsPolicy1 := []string{executablePath, "test", "-p", localPolicySetPath1, filepath.Join(workdir, "testproj-default.json"), "--no-color"}

		When(mockResolver.Resolve(policySet1)).ThenReturn("", errors.New("err"))
		When(mockResolver.Resolve(policySet2)).ThenReturn("", errors.New("err"))

		When(mockExec.CombinedOutput(expectedArgsPolicy1, envs, workdir)).ThenReturn(expectedResult, nil)

		result, err := subject.Run(ctx, executablePath, envs, workdir, extraArgs)

		ErrEquals(t, "policy_set: policy1: resolving source: err\npolicy_set: policy2: resolving source: err", err)

		Assert(t, result == "", "result is expected")

	})

	t.Run("error running one cmd", func(t *testing.T) {
		var extraArgs []string

		expectedOutputPolicy1 := fmt.Sprintf("FAIL - %s - failure\n1 tests, 0 passed, 0 warnings, 1 failure, 0 exceptions", filepath.Join(workdir, "testproj-default.json"))
		expectedOutputPolicy2 := "Success"
		sanitizedPolicy1 := "FAIL - <redacted plan file> - failure\n1 tests, 0 passed, 0 warnings, 1 failure, 0 exceptions"
		hFail := models.HashPolicyItem(sanitizedPolicy1)
		hSuccess := models.HashPolicyItem("Success")
		expectedResult := fmt.Sprintf(`[{"PolicySetName":"policy1","PolicyOutput":"FAIL - <redacted plan file> - failure\n1 tests, 0 passed, 0 warnings, 1 failure, 0 exceptions","Passed":false,"ReqApprovalCount":0,"Approvals":null,"Hashes":["%s"],"PolicyItemRegex":"(?s).+"},{"PolicySetName":"policy2","PolicyOutput":"Success","Passed":true,"ReqApprovalCount":0,"Approvals":null,"Hashes":["%s"],"PolicyItemRegex":"(?s).+"}]`, hFail, hSuccess)

		expectedArgsPolicy1 := []string{executablePath, "test", "-p", localPolicySetPath1, filepath.Join(workdir, "testproj-default.json"), "--no-color"}
		expectedArgsPolicy2 := []string{executablePath, "test", "-p", localPolicySetPath2, filepath.Join(workdir, "testproj-default.json"), "--no-color"}

		When(mockResolver.Resolve(policySet1)).ThenReturn(localPolicySetPath1, nil)
		When(mockResolver.Resolve(policySet2)).ThenReturn(localPolicySetPath2, nil)

		When(mockExec.CombinedOutput(expectedArgsPolicy1, envs, workdir)).ThenReturn(expectedOutputPolicy1, errors.New("exit status code 1"))
		When(mockExec.CombinedOutput(expectedArgsPolicy2, envs, workdir)).ThenReturn(expectedOutputPolicy2, nil)

		result, err := subject.Run(ctx, executablePath, envs, workdir, extraArgs)

		Equals(t, result, expectedResult)
		Assert(t, errors.Is(err, models.ErrPoliciesFailed), "expected failed policies, got %v", err)

	})

	t.Run("error running both cmds", func(t *testing.T) {
		var extraArgs []string

		expectedOutput := fmt.Sprintf("FAIL - %s - failure\n1 tests, 0 passed, 0 warnings, 1 failure, 0 exceptions", filepath.Join(workdir, "testproj-default.json"))
		sanitizedOutput := "FAIL - <redacted plan file> - failure\n1 tests, 0 passed, 0 warnings, 1 failure, 0 exceptions"
		hBoth := models.HashPolicyItem(sanitizedOutput)
		expectedResult := fmt.Sprintf(`[{"PolicySetName":"policy1","PolicyOutput":"FAIL - <redacted plan file> - failure\n1 tests, 0 passed, 0 warnings, 1 failure, 0 exceptions","Passed":false,"ReqApprovalCount":0,"Approvals":null,"Hashes":["%s"],"PolicyItemRegex":"(?s).+"},{"PolicySetName":"policy2","PolicyOutput":"FAIL - <redacted plan file> - failure\n1 tests, 0 passed, 0 warnings, 1 failure, 0 exceptions","Passed":false,"ReqApprovalCount":0,"Approvals":null,"Hashes":["%s"],"PolicyItemRegex":"(?s).+"}]`, hBoth, hBoth)

		expectedArgsPolicy1 := []string{executablePath, "test", "-p", localPolicySetPath1, filepath.Join(workdir, "testproj-default.json"), "--no-color"}
		expectedArgsPolicy2 := []string{executablePath, "test", "-p", localPolicySetPath2, filepath.Join(workdir, "testproj-default.json"), "--no-color"}

		When(mockResolver.Resolve(policySet1)).ThenReturn(localPolicySetPath1, nil)
		When(mockResolver.Resolve(policySet2)).ThenReturn(localPolicySetPath2, nil)

		When(mockExec.CombinedOutput(expectedArgsPolicy1, envs, workdir)).ThenReturn(expectedOutput, errors.New("exit status code 1"))
		When(mockExec.CombinedOutput(expectedArgsPolicy2, envs, workdir)).ThenReturn(expectedOutput, errors.New("exit status code 1"))

		result, err := subject.Run(ctx, executablePath, envs, workdir, extraArgs)

		Equals(t, result, expectedResult)
		Assert(t, errors.Is(err, models.ErrPoliciesFailed), "expected failed policies, got %v", err)

	})

	t.Run("parse error is not a policy failure", func(t *testing.T) {
		var extraArgs []string

		parseErrorOutput := "Error: running test: load: loading policies: load: 2 errors occurred during loading:"

		expectedArgsPolicy := []string{executablePath, "test", "-p", localPolicySetPath1, filepath.Join(workdir, "testproj-default.json"), "--no-color"}

		When(mockResolver.Resolve(policySet1)).ThenReturn(localPolicySetPath1, nil)
		When(mockExec.CombinedOutput(expectedArgsPolicy, envs, workdir)).ThenReturn(parseErrorOutput, errors.New("exit status code 1"))

		ctxSinglePolicy := command.ProjectContext{
			PolicySets: valid.PolicySets{
				PolicySets:      []valid.PolicySet{policySet1},
				PolicyItemRegex: valid.DefaultPolicyItemRegex,
			},
			ProjectName: "testproj",
			Workspace:   "default",
			Log:         log,
		}

		result, err := subject.Run(ctxSinglePolicy, executablePath, envs, workdir, extraArgs)

		Equals(t, "", result)
		ErrEquals(t, "policy_set: policy1: running conftest: exit status code 1: "+parseErrorOutput, err)
		Assert(t, !errors.Is(err, models.ErrPoliciesFailed), "must not be approvable")
	})

	t.Run("failed policies don't hide that another policy set wasn't checked", func(t *testing.T) {
		args := func(path string) []string {
			return []string{executablePath, "test", "-p", path, filepath.Join(workdir, "testproj-default.json"), "--no-color"}
		}
		When(mockResolver.Resolve(policySet1)).ThenReturn(localPolicySetPath1, nil)
		When(mockResolver.Resolve(policySet2)).ThenReturn(localPolicySetPath2, nil)
		When(mockExec.CombinedOutput(args(localPolicySetPath1), envs, workdir)).ThenReturn("FAIL - plan.json - main - no", errors.New("exit status 1"))
		When(mockExec.CombinedOutput(args(localPolicySetPath2), envs, workdir)).ThenReturn("", errors.New("no such file"))

		result, err := subject.Run(ctx, executablePath, envs, workdir, nil)

		Equals(t, "", result)
		ErrEquals(t, "policy_set: policy2: running conftest: no such file: \npolicy_set: policy1: conftest: some policies failed", err)
		Assert(t, !errors.Is(err, models.ErrPoliciesFailed), "must not be approvable")
	})
}

// A config file in the project directory comes from the pull request, so it must
// not reach conftest.
func TestRun_IgnoresConfigFileInProjectDir(t *testing.T) {
	// Prints its arguments, and the config file it gets.
	script := filepath.Join(t.TempDir(), "conftest")
	Ok(t, os.WriteFile(script, []byte(`#!/bin/sh
echo "$@"
while [ $# -gt 0 ]; do
	if [ "$1" = --config-file ]; then echo "config: $(cat "$2")"; echo "path: $2"; fi
	shift
done
`), 0700)) // #nosec G306
	trusted := filepath.Join(t.TempDir(), "trusted.toml")
	Ok(t, os.WriteFile(trusted, []byte("trusted"), 0600))

	ctx := command.ProjectContext{
		PolicySets: valid.PolicySets{PolicySets: []valid.PolicySet{{Name: "p", Path: "/policies", Source: valid.LocalPolicySet}}},
		Workspace:  "default",
		Log:        logging.NewNoopLogger(t),
	}
	subject := &ConfTestExecutorWorkflow{
		SourceResolver: &LocalSourceResolver{},
		Exec:           runtime_models.LocalExec{},
	}
	run := func(t *testing.T, file string, envs map[string]string, extraArgs ...string) string {
		t.Helper()
		// Temporary files go here, to check that none are left.
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		workdir := t.TempDir()
		if file != "" {
			Ok(t, os.WriteFile(filepath.Join(workdir, file), []byte("untrusted"), 0600))
		}
		out, err := subject.Run(ctx, script, envs, workdir, extraArgs)
		Ok(t, err)
		left, err := os.ReadDir(tmp)
		Ok(t, err)
		Equals(t, 0, len(left))
		var results []models.PolicySetResult
		Ok(t, json.Unmarshal([]byte(out), &results))
		Equals(t, 1, len(results))
		return results[0].PolicyOutput
	}

	for _, file := range []string{"conftest.toml", "conftest.yaml", "conftest.json", "Conftest.TOML"} {
		t.Run(file, func(t *testing.T) {
			out := run(t, file, nil)
			Assert(t, strings.Contains(out, "config: \n"), "expected an empty config file, got %q", out)
		})
	}
	t.Run("no config file", func(t *testing.T) {
		for _, file := range []string{"", "main.tf", "my-conftest.toml"} {
			out := run(t, file, nil)
			Assert(t, !strings.Contains(out, "--config-file"), "conftest before 0.40 doesn't know the flag, got %q", out)
		}
	})
	t.Run("config file named by the server", func(t *testing.T) {
		out := run(t, "conftest.toml", map[string]string{"CONFTEST_CONFIG_FILE": trusted})
		Assert(t, strings.Contains(out, "config: trusted\n"), "got %q", out)
	})
	t.Run("extra_args come last, so that they win", func(t *testing.T) {
		out := run(t, "conftest.toml", nil, "--config-file "+trusted)
		Assert(t, strings.HasSuffix(out, "config: trusted\npath: "+trusted+"\n"), "got %q", out)
	})
	t.Run("unreadable project directory", func(t *testing.T) {
		_, err := subject.Run(ctx, script, nil, filepath.Join(t.TempDir(), "missing"), nil)
		ErrContains(t, "looking for conftest config files", err)
		Assert(t, !errors.Is(err, models.ErrPoliciesFailed), "must not be approvable")
	})
}

// The outputs are those of conftest 0.69.0.
func TestFoundViolations(t *testing.T) {
	exit1 := errors.New("exit status 1")
	for name, output := range map[string]string{
		"stdout":      "FAIL - in.json - main - no a\n\n1 test, 0 passed, 0 warnings, 1 failure, 0 exceptions\n",
		"warning":     "WARN - in.json - main - warn a\n\n1 test, 0 passed, 1 warning, 0 failures, 0 exceptions\n",
		"json":        "[\n\t{\n\t\t\"filename\": \"in.json\",",
		"tap":         "1..1\nnot ok 1 - in.json - main - no a\n",
		"table":       "┌─────────┬─────────┐\n│ RESULT  │  FILE   │",
		"junit":       "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<testsuites>\n",
		"github":      "::group::Testing \"in.json\" against 1 policies in namespace \"main\"\n",
		"azuredevops": "##[section]Testing 'in.json' against 1 policies in namespace 'main'\n",
		"sarif":       "{\"version\":\"2.1.0\",\"$schema\":",
		"color":       "\x1b[31mFAIL\x1b[0m - in.json - main - no a\n\n\x1b[31m1 test, 0 passed, 0 warnings, 1 failure, 0 exceptions\x1b[0m\n",
		"trace":       "file: in.json | query: data.main.deny\nTRAC   Enter data.main.deny\nFAIL - in.json - main - no a\n",
		"trace only":  "file: in.json | query: data.main.deny\nTRAC   Enter data.main.deny\nTRAC   | Redo data.main.deny = _\n",
		"print":       "PRNT   p.rego:3: Error: printed by the policy\n\nFAIL - in.json - main - no a\n",
		"message":     "FAIL - in.json - main - bad\nError: this is part of the message\n",
	} {
		Assert(t, foundViolations(output, exit1), "%s has violations", name)
	}
	for name, output := range map[string]string{
		"parse error":    "Error: running test: load: loading policies: load: 1 error occurred during loading:\nbad/p.rego:2: rego_parse_error: unexpected eof token\n\tdeny[ {\n",
		"missing policy": "Error: running test: load: loading policies: load: 1 error occurred during loading: stat nope: no such file or directory\n",
		"quoted policy":  "Error: running test: load: loading policies: load: 1 error occurred during loading: p.rego:7: rego_parse_error: unexpected in keyword\n\tFAIL - in.json - main - 1 test, 0 passed ]\nFAIL - in.json\n",
		"unknown flag":   "Error: unknown flag: --nope\n",
		"no output":      "",
		"blank output":   "\n",
		"out of memory":  "fatal error: failed to reserve page summary memory\n\nruntime stack:\n",
		"late crash":     "runtime: out of memory\nfatal error: out of memory\n\ngoroutine 1 [running]:\n",
		"panic":          "panic: runtime error: invalid memory address or nil pointer dereference\n[signal SIGSEGV: segmentation violation]\n\ngoroutine 1 [running]:\n",
	} {
		Assert(t, !foundViolations(output, exit1), "%s has no violations", name)
	}

	for script, exp := range map[string]bool{"exit 1": true, "exit 2": true, "exit 126": false, "exit 127": false, "kill -9 $$": false} {
		err := exec.Command("sh", "-c", script).Run()
		Equals(t, exp, foundViolations("FAIL - in.json - main - no a\n", err))
	}
}

func TestConftestTestCommandArgs_build(t *testing.T) {
	// Arguments are handed to conftest as a vector rather than spliced into a
	// shell command line, so anything that used to rely on the shell splitting
	// a value on whitespace has to be split here instead. Two configurations
	// depend on that: a policy set `path` with extra flags appended (there is
	// no list form for `path`, so this is the only way to express it), and the
	// `extra_args` form used by the policy checking documentation.
	cases := []struct {
		description string
		policyPaths []string
		extraArgs   []string
		expArgs     []string
	}{
		{
			description: "plain path is untouched",
			policyPaths: []string{"/home/atlantis/conftest_policies"},
			expArgs: []string{"conftest", "test", "-p", "/home/atlantis/conftest_policies",
				"/tmp/default.json", "--no-color"},
		},
		{
			description: "path carrying an extra flag is split",
			policyPaths: []string{"/atlantis-data/terraform-policy/policy --namespace=standards"},
			expArgs: []string{"conftest", "test", "-p", "/atlantis-data/terraform-policy/policy",
				"--namespace=standards", "/tmp/default.json", "--no-color"},
		},
		{
			// This is the form used in policy-checking.md.
			description: "extra_args entry carrying a flag and its value is split",
			policyPaths: []string{"/home/atlantis/conftest_policies"},
			extraArgs:   []string{"-p /home/atlantis/conftest_policies/", "--all-namespaces"},
			expArgs: []string{"conftest", "test", "-p", "/home/atlantis/conftest_policies",
				"/tmp/default.json", "--no-color", "-p", "/home/atlantis/conftest_policies/",
				"--all-namespaces"},
		},
		{
			description: "quoting expresses a genuine space in a path",
			policyPaths: []string{`"/home/atlantis/my policies"`},
			expArgs: []string{"conftest", "test", "-p", "/home/atlantis/my policies",
				"/tmp/default.json", "--no-color"},
		},
		{
			// Splitting is not shell interpretation: metacharacters become
			// ordinary arguments and are never executed.
			description: "shell metacharacters become literal arguments",
			policyPaths: []string{"/policies; id"},
			expArgs: []string{"conftest", "test", "-p", "/policies;", "id",
				"/tmp/default.json", "--no-color"},
		},
		{
			description: "unbalanced quote falls back to the value as a single argument",
			policyPaths: []string{"/home/o'brien/policies"},
			expArgs: []string{"conftest", "test", "-p", "/home/o'brien/policies",
				"/tmp/default.json", "--no-color"},
		},
	}

	for _, c := range cases {
		t.Run(c.description, func(t *testing.T) {
			policyArgs := make([]Arg, 0, len(c.policyPaths))
			for _, p := range c.policyPaths {
				policyArgs = append(policyArgs, NewPolicyArg(p))
			}
			args := ConftestTestCommandArgs{
				PolicyArgs: policyArgs,
				ExtraArgs:  c.extraArgs,
				InputFile:  "/tmp/default.json",
				Command:    "conftest",
			}

			got, err := args.build()

			Ok(t, err)
			Equals(t, c.expArgs, got)
		})
	}
}

func TestConftestTestCommandArgs_buildExpandsEnvVars(t *testing.T) {
	// The previous shell-based command line expanded environment variables in
	// administrator-configured values. Expansion is done here now, without a
	// shell.
	args := ConftestTestCommandArgs{
		PolicyArgs: []Arg{NewPolicyArg("$POLICY_DIR --namespace=$POLICY_NS")},
		ExtraArgs:  []string{"--data $POLICY_DATA"},
		// The input file is named after the project and workspace, which come
		// from a pull request, so it is never expanded.
		InputFile: "/tmp/$NOT_EXPANDED.json",
		Command:   "conftest",
		Env:       map[string]string{"POLICY_DIR": "/policies", "POLICY_NS": "standards", "POLICY_DATA": "/data"},
	}

	got, err := args.build()

	Ok(t, err)
	Equals(t, []string{"conftest", "test", "-p", "/policies", "--namespace=standards",
		"/tmp/$NOT_EXPANDED.json", "--no-color", "--data", "/data"}, got)
}

func TestSplitConfiguredArgPreservesExpansionIntent(t *testing.T) {
	t.Setenv("CONFTEST_PROCESS_ONLY", "process-value")
	t.Setenv("CONFTEST_PRECEDENCE", "process-value")

	env := map[string]string{
		"CONFTEST_VALUE":        "configured-value",
		"CONFTEST_WITH_SPACE":   "configured value",
		"CONFTEST_COMPLEX":      `space ; $(id) $CONFTEST_VALUE`,
		"CONFTEST_PREFIX_VALUE": "joined-secret",
		"CONFTEST_PRECEDENCE":   "workflow-value",
	}
	tests := []struct {
		description string
		value       string
		expected    []string
	}{
		{
			description: "unquoted reference expands",
			value:       `$CONFTEST_VALUE`,
			expected:    []string{"configured-value"},
		},
		{
			description: "double quoted reference expands without splitting its value",
			value:       `"$CONFTEST_WITH_SPACE"`,
			expected:    []string{"configured value"},
		},
		{
			description: "unquoted reference does not split its expanded value",
			value:       `--data $CONFTEST_WITH_SPACE`,
			expected:    []string{"--data", "configured value"},
		},
		{
			description: "single quoted reference remains literal",
			value:       `'$CONFTEST_VALUE'`,
			expected:    []string{"$CONFTEST_VALUE"},
		},
		{
			description: "escaped unquoted reference remains literal",
			value:       `\$CONFTEST_VALUE`,
			expected:    []string{"$CONFTEST_VALUE"},
		},
		{
			description: "escaped double quoted reference remains literal",
			value:       `"\$CONFTEST_VALUE"`,
			expected:    []string{"$CONFTEST_VALUE"},
		},
		{
			description: "mixed quoting preserves each segment's expansion intent",
			value:       `prefix-'$CONFTEST_VALUE'-"$CONFTEST_VALUE"-\$CONFTEST_VALUE`,
			expected:    []string{"prefix-$CONFTEST_VALUE-configured-value-$CONFTEST_VALUE"},
		},
		{
			description: "quote boundary cannot synthesize an expandable variable name",
			value:       `'$CONFTEST_PREFIX_'VALUE`,
			expected:    []string{"$CONFTEST_PREFIX_VALUE"},
		},
		{
			description: "expanded value is not parsed or expanded again",
			value:       `$CONFTEST_COMPLEX`,
			expected:    []string{`space ; $(id) $CONFTEST_VALUE`},
		},
		{
			description: "process environment remains available",
			value:       `$CONFTEST_PROCESS_ONLY`,
			expected:    []string{"process-value"},
		},
		{
			description: "process environment matches child precedence",
			value:       `$CONFTEST_PRECEDENCE`,
			expected:    []string{"process-value"},
		},
		{
			description: "malformed quoting is passed through without expansion",
			value:       `'$CONFTEST_VALUE`,
			expected:    []string{"'$CONFTEST_VALUE"},
		},
	}

	for _, test := range tests {
		t.Run(test.description, func(t *testing.T) {
			Equals(t, test.expected, splitConfiguredArg(test.value, env))
		})
	}
}

func TestConftestTestCommandArgs_buildProtectsBothConfiguredSources(t *testing.T) {
	args := ConftestTestCommandArgs{
		PolicyArgs: []Arg{NewPolicyArg(`'$CONFTEST_SECRET'`)},
		ExtraArgs:  []string{`--namespace=\$CONFTEST_SECRET`},
		InputFile:  "/tmp/$CONFTEST_SECRET.json",
		Command:    "conftest",
		Env:        map[string]string{"CONFTEST_SECRET": "sensitive-value"},
	}

	got, err := args.build()

	Ok(t, err)
	Equals(t, []string{"conftest", "test", "-p", "$CONFTEST_SECRET",
		"/tmp/$CONFTEST_SECRET.json", "--no-color", "--namespace=$CONFTEST_SECRET"}, got)
}
