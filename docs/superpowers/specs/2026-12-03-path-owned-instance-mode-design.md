# Path-Owned Instance Mode Design

**Source decision:** [Kubelantis ADR 0012 at `da50e651`](https://github.com/Kubelantis/atlantis/blob/da50e651de0e13f641f575682649ce01a323c402/docs/adr/0012-per-instance-commands-with-path-owned-autodiscovery.md), which supersedes ADR 0011.

## Intent

Allow one infrastructure repository to be served by separate Atlantis installations for environments such as dev, staging, and prod. Each installation has its own cloud and VCS identity and can execute only projects under operator-owned directory patterns. Pull requests cannot change ownership.

## Goals

- Keep legacy single-instance behavior unchanged unless instance mode is configured.
- Load one operator-owned installation map on every participating server.
- Derive a unique command and VCS status name from the selected instance.
- Disable the shared `run` alias in instance mode while retaining the selected command and bot mention.
- Filter configured and auto-discovered projects by `owned_dirs` before hooks or execution.
- Refuse targeted commands outside owned directories.
- Gate pull-request code execution with stable-ID approvers and optional base-branch CODEOWNERS approval.
- Provide `validate-instances` and Bitbucket Cloud single-file reads.

## Non-goals

- Cross-instance queues, RPC, shared plans, or leader election.
- Repository-side instance tags or a cross-instance apply catalog.
- Automatic ownership transfer between installations.
- Changing existing project/workspace parallelism or intra-instance HA behavior.

## Configuration

The server-side repo configuration selects an instance:

```yaml
instance: prod
repos:
- id: github.com/acme/infra
  autodiscover:
    mode: enabled
    ignore_paths: [envs/prod/modules/**]
  plan_requirements: [approved, code_owners]
  apply_requirements: [approved, code_owners, undiverged]
```

`--instance-config` points at the installation map:

```yaml
instances:
  dev:
    owned_dirs: ['^envs/dev/']
    bot: atlantis-dev-bot
  prod:
    owned_dirs: ['^envs/prod/']
    bot: atlantis-prod-bot
    approvers: ['user-stable-id']
```

An entry may override `executable_name` and `status_name`; otherwise they are `atlantis-<name>` and `atlantis/<name>`. Instance names use `^[a-z][a-z0-9-]{0,62}$`. Owned-directory expressions must be repository-relative and anchored with `^`. Validation rejects duplicate YAML keys, invalid expressions, shared bots/commands/statuses, and patterns whose literal prefixes overlap.

## Command and execution boundary

Instance mode accepts only its derived executable name and `@<bot>` mention. It ignores `run`. Project selection uses standard `atlantis.yaml` plus existing autodiscovery, then retains only projects whose normalized repository-relative directory matches the selected instance. Explicit projects outside ownership are ignored; a targeted `-d` or `-p` outside ownership is refused. An event with no local projects produces no hooks or command output.

Ownership is checked before pre-workflow hooks and again when project contexts are built so a hook cannot move work across the boundary. The API and drift paths use the same scope evaluator.

## Reviewer gate

`approvers` restricts the existing `approved` requirement to stable account IDs. `code_owners` is accepted for plan, apply, and import requirements and checks approvals against CODEOWNERS read from the base branch. The gate runs before hooks, tool discovery, or plan execution. Neither mechanism accepts the pull-request author's approval.

## Compatibility and rollout

Without top-level `instance`, no installation map is required and command, discovery, approval, and status behavior remains unchanged. Instance mode refuses startup when configuration is incomplete or identity validation fails. Operators validate the map in deployment CI, deploy lower environments beside the legacy server, require instance-scoped current-head statuses, then retire the legacy server before enabling prod.

