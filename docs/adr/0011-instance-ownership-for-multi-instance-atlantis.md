# 11. Instance ownership for multi-instance Atlantis

Date: 2026-12-02

## Status

Superseded by [0012](0012-per-instance-commands-with-path-owned-autodiscovery.md)

## Context

A Terraform mono-repo with dev, staging and prod environments is usually served by one Atlantis, which holds credentials for every environment. `terraform plan` runs code from the pull request, for example through `data "external"`, so anyone who can open a pull request can run code with prod credentials. Approvals, policies and the audit trail are shared, so prod can't be stricter than dev.

Running one instance per environment, each with its own cloud identity, makes the cloud account the security boundary: dev's credentials can't read prod state or apply there. ADR 0010 proposed this, using the upstream features for several servers on one repository: a repo config file per server (`repo_config_file`), a command name per server (`--executable-name`), and per-server requirements. Checking the code found that those features don't keep a server to its own projects:

- **Commands reach every instance.** The VCS delivers every pull request and comment event to each webhook. Besides its own executable name and `@<bot user>`, every server accepts the hard-coded alias `run` (`CommentParser.Parse`), so `run apply` applies on every instance the commenter is authorized for.
- **Hooks run before approval.** Pre-workflow hooks run in a clone of the pull request's head, with the server's credentials, before any project is built and before `plan_requirements` are checked. Post-workflow hooks run after every autoplan. Terragrunt and CDK Terrain discovery wait only for `approved`.
- **A missing or empty config plans anything.** Autodiscovery then plans every modified directory, and a targeted `plan -d <dir>` builds a default project for any directory. Neither turning autodiscovery off nor `--silence-no-projects` prevents the second.
- **Pull requests control the mapping.** The repo config is read from the pull request's head, so a pull request can add a directory to any instance.
- **Nothing ties a project to one instance.** With one file per server, a directory can be listed for two instances, or for none, unnoticed.
- **Reviewer approval depends on the VCS.** Atlantis's `approved` counts any approval but the author's. On GitHub, `mergeable` includes branch protection, so required code-owner review counts. On Bitbucket Cloud, `PullIsMergeable` only checks for merge conflicts, so no combination of today's requirements waits for a code owner.

Bitbucket Cloud also can't read a single file without cloning: `GetFileContent` isn't implemented and `SupportsSingleFileDownload` returns `false`.

## Decision

Run one Atlantis instance per environment, and add an opt-in **instance mode** to the fork in which every instance checks which projects it owns before doing anything.

**Instances.** Each instance is its own Helm release with its own cloud identity, VCS identity (a GitHub App, or a Bitbucket bot account or access token), webhook URL and secret, S3 plan and log stores, and commit status name. Prod runs in a separate cluster or account where possible. Instance names are free-form: an environment, a cloud, a product or a team.

**Server side.** Instance mode is turned on by a block in the server-side `repos.yaml`, which pull requests can't change:

```yaml
instance:
  name: aws-prod
  allowed_dirs: ['^envs/prod/']        # optional
  approvers: ['{4f1c…}', '{9a2e…}']    # optional, account IDs
```

Without the block, a server behaves as today, so single-instance setups and teams moving from upstream Atlantis are unaffected.

**Repo side.** One shared `atlantis.yaml` declares the instance names once, and every project, per directory and workspace, names exactly one:

```yaml
version: 3
instances: [aws-dev, aws-staging, aws-prod]
projects:
- dir: envs/prod/app
  workspace: default
  instance: aws-prod
```

Every instance validates the whole file the same way. It refuses the file if a project has no `instance`, names one not in `instances`, or shares its directory and workspace with another instance's project. One file per instance through `repo_config_file` stays supported as the upstream-compatible alternative; there, every project in the instance's file is owned by that instance.

**Ownership comes first.** For every autoplan and comment command, an instance:

1. finds its projects: those tagged with its name, narrowed by `-p` or `-d`. It never falls back to autodiscovery, so a missing or empty config means no projects;
2. if it owns none, ignores the command completely: no clone where the VCS can read the config without one, no hooks, no `init` or `plan`, no comment;
3. if it owns some, runs pre-workflow hooks, tool discovery and the command only once the reviewer gate below is met;
4. runs `init` and `plan` (or the requested command) and post-workflow hooks for its projects only, and posts the output.

**One shared command name.** Because every instance checks ownership, `atlantis plan` and `run plan` behave the same, and distinct executable names aren't needed; teams may still set them. An untargeted `plan` runs on every instance that owns projects in the pull request. Untargeted `apply`, `unlock` and `import` are refused when the pull request's projects belong to more than one instance: the reply names the instances and asks for `-p` or `-d`. The guard depends on the shared file as a catalog of every instance's projects: each instance reads the same tags, so each reaches the same answer. In the one-file-per-instance layout an instance can't see the others' projects, so there is no guard. That layout needs distinct executable names per instance, or `-p` or `-d` on every `apply`, `unlock` and `import`.

**Reviewer approval.** Two new ways to require a designated reviewer, the same on every VCS. An organization uses either or both:

- a `code_owners` requirement for `plan_requirements`, `apply_requirements` and `import_requirements`. Every changed file that has owners needs an approval from one of them. Owners come from `CODEOWNERS` on the base branch, so a pull request can't change its own owners. They are users or VCS teams or groups;
- the `approvers` list, of stable account IDs. With it set, `approved` counts only those accounts.

Neither counts the author's approval. The same gate covers plans, pre- and post-workflow hooks and tool discovery, so no pull request code runs with an instance's credentials before that review.

**Ownership is editable by pull requests.** The `instance` tags live in the repo, so a pull request can add, move or remove a project's owner. That is intended: ownership changes go through the same review as any other change, and they show in the diff. A pull request that removes a project's `aws-prod` tag leaves prod owning nothing in it, so prod ignores it. The reviewer gate, `CODEOWNERS` entries for `atlantis.yaml` and branch rules on the VCS are what catch such a change, not the instance.

**Directory boundary.** `allowed_dirs` is optional. Instance tags come from the pull request, so a pull request could tag a dev directory for prod. `allowed_dirs` is the only limit a pull request can't change; it's recommended for prod. An organization may instead rely on reviewer approval, a CI or lint check that tags match directories, or credentials and runners scoped to one environment. If `allowed_dirs` is used, operators keep the instances' patterns from overlapping.

**Fork work, in order, all opt-in:**

1. instance mode core: the block, ownership before hooks, ignoring commands that own nothing, no autodiscovery fallback, targeted commands limited to owned projects;
2. the `instances` and `instance` keys with validation;
3. the multi-instance guard on untargeted apply, unlock and import;
4. the reviewer gate: `code_owners` and `approvers`, covering plans, hooks and tool discovery;
5. `allowed_dirs`;
6. Bitbucket Cloud `GetFileContent`, so instances can check ownership without cloning.

**Rollout.**

1. Accept this ADR.
2. Build items 1–4, with tests for each case in Context.
3. Add `instances` and the `instance` tags to `atlantis.yaml`, and `CODEOWNERS` entries for `envs/<env>/**` and the repo config.
4. Deploy dev and staging with instance mode beside the current Atlantis, and compare plans on real pull requests.
5. Deploy prod with the reviewer gate, `allowed_dirs` and its own cluster or account, one project group at a time.
6. Retire the shared instance and its broad credentials.

**Alternatives considered.**

- **One instance with per-project requirements and team allowlists.** Every environment's credentials stay in one place, and pull request code still runs with prod credentials during plan.
- **Distinct executable names only (ADR 0010).** The `run` alias reaches every instance, and nothing else in the list in Context is addressed.
- **A separate opt-in flag per problem.** It could close the same cases, but an operator who misses one flag reopens it. One block is harder to half-configure.
- **Reading the repo config from the base branch.** A pull request couldn't change its instance's projects, but commands and hooks would still reach every instance, and a new project isn't planned until its config change merges.
- **Projects defined only in server-side config.** Every project change becomes a platform deployment.
- **An `-x <instance>` comment flag.** A forgotten or mistyped flag silently does nothing; the ownership check needs no flag.

## Consequences

- A pull request can only reach instances that own its projects, and no pull request code runs with an instance's credentials before the reviewer gate, through plans, hooks or tool discovery.
- Engineers keep one command name. Commands for instances that own nothing get no reply.
- Prod gets stricter rules than dev: reviewer approval, `allowed_dirs`, policies and no repo-side overrides.
- Three instances to run, upgrade and monitor, each with its own VCS identity and credentials.
- The shared `atlantis.yaml` uses fork-only keys, which upstream Atlantis rejects. The one-file-per-instance layout stays portable.
- On Bitbucket Cloud, instances clone to check ownership until `GetFileContent` is implemented. Cloning runs no pull request code, so it costs time, not safety.
- `code_owners` reads `CODEOWNERS` and team or group members through the VCS, an API call or two per check. `approvers` needs no calls, but changing it is a platform deployment.
- Without `allowed_dirs`, keeping an instance to its environment's directories depends on review, CI or credential scoping.
- Because ownership is editable by pull requests, a pull request that retags or untags a project changes which instance plans it, or leaves it unplanned. Review and `CODEOWNERS` on `atlantis.yaml` are what stop an unwanted change; instance mode doesn't.
- The guard on untargeted `apply`, `unlock` and `import` exists only with the shared `atlantis.yaml`.
- This supersedes ADR 0010.
- Open:
  - commit statuses for pull requests an instance owns nothing in, which required checks may need;
  - whether Bitbucket Cloud's API can list a workspace group's members for `CODEOWNERS`;
  - separate plan and apply credentials, since native `env` applies to every step;
  - caller identity (ADR 0008). Keep the API off on prod until then.
