# Path-Owned Instance Mode Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Implement ADR 0012's opt-in, operator-owned multi-instance isolation while preserving legacy Atlantis behavior.

**Architecture:** Parse and validate a shared installation map at startup, select the instance named by server-side repo configuration, and inject one immutable scope evaluator into parsing, hooks, command building, API, and drift paths. Derive the instance command and status names before controllers are built; keep existing project discovery and execution machinery behind the scope boundary.

**Tech Stack:** Go 1.27.1, Cobra/Viper, `go.yaml.in/yaml/v4`, existing config/parser and VCS abstractions, Helm.

**Spec:** `docs/superpowers/specs/2026-12-03-path-owned-instance-mode-design.md`

## Global Constraints

- Instance mode is opt-in through top-level server config `instance`; absent means byte-for-byte legacy behavior at public boundaries.
- Ownership comes only from the operator-owned installation map, never `atlantis.yaml` or pull-request code.
- No hook, tool discovery, process execution, API plan/apply, or drift remediation may run for a foreign directory.
- Preserve existing intra-instance HA, project/workspace parallelism, and pool-size behavior.
- Do not submit the implementation upstream until the repository's ADR process accepts the decision.

## Review Focus

- Regex ownership patterns with overlapping prefixes, root paths, traversal, and platform path separators.
- Bot mentions and custom executables must not re-enable `run` or another instance's command.
- Missing/invalid repo config and foreign-only changes must run no hooks or executable code.
- Targeted directory/project, API, and drift paths must use the same ownership evaluator as autoplan.
- Approval data must be tied to stable account IDs, current PR head, base-branch CODEOWNERS, and exclude the author.

---

### Task 1: Installation Map and Startup Identity

**Files:**
- Create: `server/core/instance/config.go`
- Create: `server/core/instance/config_test.go`
- Create: `cmd/validate_instances.go`
- Create: `cmd/validate_instances_test.go`
- Modify: `server/core/config/raw/global_cfg.go`
- Modify: `server/core/config/valid/global_cfg.go`
- Modify: `server/user_config.go`
- Modify: `cmd/server.go`
- Modify: `server/server.go`
- Modify: `server/events/comment_parser.go`
- Modify: `main.go`

**Interfaces:**
- Produces: `instance.Load(path string) (*instance.Installation, error)`, `(*Installation).Select(name string) (*instance.Scope, error)`, `(*Scope).OwnsDir(dir string) bool`, and `CommentParser.StrictExecutable bool`.

- [ ] Write failing installation-map tests for duplicate keys, invalid names/regexes, missing bot/owned dirs, collisions, overlap, derivation, and directory matching.
- [ ] Run `go test ./server/core/instance -count=1` and verify the package or symbols are missing.
- [ ] Implement the installation model and pure validator.
- [ ] Add failing command/startup tests for `validate-instances`, top-level `instance`, required `--instance-config`, derived names, bot mismatch, and strict command parsing.
- [ ] Wire startup selection before controller construction; keep legacy defaults when instance mode is absent.
- [ ] Run `go test ./server/core/instance ./server/core/config/... ./cmd ./server/events -run 'Test.*(Instance|StrictExecutable|ValidateInstances)' -count=1`.

### Task 2: Central Ownership Selection Before Hooks and Execution

**Files:**
- Create: `server/events/instance_scope.go`
- Create: `server/events/instance_scope_test.go`
- Modify: `server/events/project_command_builder.go`
- Modify: `server/events/pre_workflow_hook_runner.go`
- Modify: `server/controllers/events/events_controller.go`
- Modify: `server/server.go`
- Test: corresponding builder/controller tests.

**Interfaces:**
- Consumes: Task 1 `*instance.Scope`.
- Produces: `InstanceProjectSelector.Select(valid.RepoCfg)`, `AuthorizeDir(string)`, and preflight selection used by webhook and project command paths.

- [ ] Write failing tests for explicit projects, autodiscovery, foreign-only changes, targeted `-d`/`-p`, mixed ownership, ignored module paths, traversal, and hook-time revalidation.
- [ ] Run focused tests and verify failures are caused by missing scope enforcement.
- [ ] Implement immutable selection and authorize every public project-builder result.
- [ ] Add a pre-hook ownership preflight using single-file config reads when supported and clone-without-execution otherwise.
- [ ] Run `go test ./server/events ./server/controllers/events -run 'Test.*Instance' -count=1` and the focused race test.

### Task 3: API, Drift, and Stored-Work Boundaries

**Files:**
- Modify: `server/controllers/api_controller.go`
- Modify: `server/controllers/api_types.go`
- Modify: `server/core/drift/remediation.go`
- Modify: cancel/unlock/pull-close event paths and tests.

**Interfaces:**
- Consumes: Task 2 selector and Task 1 instance name.
- Produces: optional API `instance` field; mismatch returns HTTP 400 and foreign scope returns HTTP 403.

- [ ] Write failing `ServeHTTP` tests proving foreign API/drift targets make zero runner calls.
- [ ] Thread the central evaluator through plan, apply, remediation, cancel, unlock, and historical cleanup.
- [ ] Preserve local cleanup for projects removed from the current repository config.
- [ ] Run controller, drift, and affected event tests.

### Task 4: Reviewer Gate

**Files:**
- Create: `server/events/codeowners_requirement.go`
- Create: `server/events/codeowners_requirement_test.go`
- Modify: requirement constants/validation, VCS client abstractions/providers/mocks, pull status models, and requirement handler tests.

**Interfaces:**
- Consumes: Task 1 `Scope.Approvers`.
- Produces: stable-ID approval filtering and `code_owners` requirement evaluation against base-branch CODEOWNERS.

- [ ] Write failing tests for author exclusion, stable IDs, stale approvals, unmatched files, teams/groups, missing CODEOWNERS, and provider errors.
- [ ] Add the requirement schema and provider-neutral owner/approval model.
- [ ] Fetch CODEOWNERS from the base branch and enforce the gate before hooks/tool discovery/plan.
- [ ] Implement provider adapters where membership APIs exist; fail closed where they do not.
- [ ] Run requirement and VCS provider tests.

### Task 5: CLI, Bitbucket Single-File Read, Helm, and Documentation

**Files:**
- Modify: `server/events/vcs/bitbucketcloud/client.go` and tests.
- Modify: Helm chart values/deployment templates and focused tests.
- Modify: server configuration and operator documentation.

**Interfaces:**
- Consumes: Task 1 installation parser and flags.
- Produces: `atlantis validate-instances <file>`, `--instance-config`, chart `instanceConfig`, and Bitbucket Cloud `GetFileContent`.

- [ ] Write failing Bitbucket API tests for found, absent, unauthorized, malformed, and base-branch file reads.
- [ ] Implement single-file reads and advertise support.
- [ ] Add focused Helm render tests for legacy and selected-instance configurations.
- [ ] Document commands, map validation, webhook identities, required statuses, rollout, and rollback.
- [ ] Run provider tests, Helm lint/render tests, and website build.

### Task 6: End-to-End Isolation and Final Verification

**Files:**
- Create: multi-instance controller fixtures/tests under `server/controllers/events`.

**Interfaces:**
- Consumes: Tasks 1-5.

- [ ] Add two-instance webhook tests for dev-only, prod-only, shared-module, broad command, targeted command, approval denial, and foreign API requests.
- [ ] Prove an event with no local ownership performs no hook, process, comment, or status write.
- [ ] Prove intra-instance HA and parallelism remain unchanged.
- [ ] Run `make test`, focused race tests, `make check-fmt`, and `make build-service`; report any broader environmental failures separately.

