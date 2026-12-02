# 12. Per-instance commands with path-owned autodiscovery

Date: 2026-12-02

## Status

Proposed

## Context

A Terraform mono-repo with dev, staging and prod environments is usually served by one Atlantis, which holds credentials for every environment. `terraform plan` runs code from the pull request, for example through `data "external"`, so anyone who can open a pull request can run code with prod credentials. Running one instance per environment, each with its own cloud identity, makes the cloud account the security boundary.

ADR 0010 proposed this with upstream's features for several servers on one repository. ADR 0011 added an instance mode in which each project in a shared `atlantis.yaml` names its instance, and one shared `atlantis` command reaches every instance. Reviewing 0011 showed that ownership kept in the repository has costs:

- **Pull requests control ownership.** The tags are read from the pull request, so a pull request can retag a prod project to dev, or untag it, and prod then silently ignores it.
- **The guard needs a catalog.** With one shared command, refusing an untargeted `apply` across instances depends on the shared file, which is editable by the pull request, and doesn't exist in the one-file-per-instance layout.
- **Every project must be listed and tagged.** Adding a service means editing `atlantis.yaml`, and a missing tag leaves it unplanned.

Other findings from the code still apply whatever the layout:

- **Commands reach every instance.** The VCS delivers every event to each webhook, and every server accepts the hard-coded alias `run` besides its own executable name and `@<bot user>` (`CommentParser.Parse`).
- **Hooks run before approval.** Pre-workflow hooks run in a clone of the pull request's head, with the server's credentials, before any project is built or any requirement checked. Post-workflow hooks run after every autoplan. Terragrunt and CDK Terrain discovery wait only for `approved`.
- **Targeted commands reach any directory.** `plan -d <dir>` builds a default project for a directory that isn't configured.
- **No code-owner gate on Bitbucket Cloud.** Atlantis's `approved` counts any approval but the author's. `PullIsMergeable` on Bitbucket Cloud only checks for merge conflicts, so no combination of today's requirements waits for a code owner.

- **Names must be unique across the installation.** Each instance sees only its own config, so a duplicate instance name, a colliding `--executable-name`, a shared bot user or overlapping directories would go unnoticed, and one comment could reach two instances.

Autodiscovery already exists: with `autodiscover.mode: enabled`, Atlantis finds projects in the pull request's modified directories, and `ignore_paths` excludes directories such as shared modules. Server-side autodiscovery settings take precedence over the repo's.

## Decision

Run one Atlantis instance per environment. Each instance owns directories, set in its server-side config, finds its projects there by autodiscovery, and answers only to its own command.

**Instances.** Each instance is its own Helm release with its own cloud identity, VCS identity (a GitHub App, or a Bitbucket bot account or access token), webhook URL and secret, S3 plan and log stores, and commit status name. Prod runs in a separate cluster or account where possible.

**Installation map.** All instances serving a repository are described in one operator-owned file, a YAML map keyed by instance name. It lives in the deployment repository, never in the Terraform repository, so pull requests can't change it:

```yaml
# installation.yaml: one file for every instance
instances:
  dev:     { owned_dirs: ['^envs/dev/'],     bot: atlantis-dev-bot }
  staging: { owned_dirs: ['^envs/staging/'], bot: atlantis-stg-bot }
  prod:    { owned_dirs: ['^envs/prod/'],    bot: atlantis-prod-bot, approvers: ['{4f1c…}'] }
```

- **Names can't repeat.** They are map keys, and Atlantis's YAML parser rejects a repeated key (`mapping key "prod" already defined`). The command (`atlantis-<name>`) and the commit status name are derived from the key, so they can't collide either.
- **Every instance gets the whole map.** Each Helm release renders only its own instance (`--set instance=prod`), but mounts the whole map. That works the same when instances run in different clusters.
- **Checked at startup.** An instance refuses to start if its name isn't in the map, if the bot user of its VCS credentials isn't its entry's `bot`, if two entries share a bot user, a custom executable name or a status name, or if any two `owned_dirs` overlap. It logs its effective command names.
- **Checked before deploy.** `atlantis validate-instances installation.yaml` runs the same checks in the deployment repository's CI, and the chart repeats them at render time. Helm's own values parsing may silently keep the last of two duplicate keys, so the chart doesn't rely on it.

**Instance mode.** A server is told which entry is its own, and reads the rest of its settings from the server-side `repos.yaml`, which pull requests can't change:

```yaml
instance: prod                     # entry in installation.yaml; command: atlantis-prod
repos:
- id: bitbucket.org/acme/infra
  autodiscover:
    mode: enabled
    ignore_paths: ['envs/prod/modules/**']
  plan_requirements:   [approved, code_owners]
  apply_requirements:  [approved, code_owners, undiverged]
  import_requirements: [approved, code_owners, undiverged]
  allowed_overrides: []
```

Without `instance`, a server behaves as today. With it, the server:

- **answers to its own command only.** Its executable name is `atlantis-<name>` unless its entry sets another; it also accepts `@<bot user>`, and not the `run` alias. `atlantis-prod apply` can only ever reach prod;
- **owns directories, not tags.** Its projects are those in its `owned_dirs`: discovered there from the pull request's changes, or listed in `atlantis.yaml` under them. Projects outside `owned_dirs` are ignored, whatever `atlantis.yaml` says;
- **ignores pull requests it owns nothing in.** No clone where the VCS can read files without one, no hooks, no plan, no comment;
- **refuses targeted commands outside its directories.** `-d` or `-p` must name an owned project;
- **waits for the reviewer gate** before pre-workflow hooks, tool discovery and plans, as below.

**`atlantis.yaml` is optional.** It stays standard upstream syntax and holds per-project settings, such as a Terraform version or `when_modified`. A listed project takes precedence over a discovered one in the same directory, as autodiscovery already works. Ownership never comes from it.

**Reviewer approval.** Two new ways to require a designated reviewer, the same on every VCS; an organization uses either or both:

- a `code_owners` requirement for `plan_requirements`, `apply_requirements` and `import_requirements`. Every changed file that has owners needs an approval from one of them. Owners come from `CODEOWNERS` on the base branch, so a pull request can't change its own owners;
- the `approvers` list in the instance's entry, of stable account IDs. With it set, `approved` counts only those accounts.

Neither counts the author's approval. The gate covers plans, pre- and post-workflow hooks and tool discovery, so no pull request code runs with an instance's credentials before that review.

**Operator rules.**

- `owned_dirs` of different instances don't overlap; the installation map checks enforce it.
- Every server serving the repository has an entry. A server without `instance` still answers `atlantis` and `run`, so none may remain once the instances are live.
- `ignore_paths` lists shared modules and other directories that aren't projects.
- Instance names mirror the directories (`envs/prod` → `atlantis-prod`), so engineers know what to type. Plan comments show the exact command to copy.

**Fork work, in order, all opt-in:**

1. instance mode and the installation map: the map and its startup checks, the derived executable and status names, `run` off, `owned_dirs` filtering of discovered and listed projects, ignoring pull requests the instance owns nothing in, and targeted commands limited to owned projects;
2. the reviewer gate: `code_owners` and `approvers`, covering plans, hooks and tool discovery;
3. `atlantis validate-instances`, and the same checks in the chart;
4. Bitbucket Cloud `GetFileContent`, so an instance can tell whether it owns anything without cloning.

**Rollout.**

1. Accept this ADR and build items 1 to 3, with a test for each finding in Context.
2. Add `CODEOWNERS` entries for `envs/<env>/**`, write `installation.yaml`, and run `atlantis validate-instances` in the deployment repository's CI.
3. Deploy dev and staging with instance mode beside the current Atlantis, and compare plans on real pull requests.
4. Deploy prod with the reviewer gate in its own cluster or account, one directory group at a time.
5. Retire the shared instance and its broad credentials.

**Alternatives considered.**

- **One shared command with tagged projects (ADR 0011).** Ownership is editable by pull requests, the cross-instance guard needs a catalog, and every project must be listed.
- **One shared command with path-owned autodiscovery.** Safe if `apply`, `unlock` and `import` always need `-p` or `-d`, but engineers then type a project for every apply, and the history shows less about which environment a command targeted.
- **Tagged projects with per-instance commands.** It keeps the listing and tagging work without the ownership benefit.
- **Distinct executable names only (ADR 0010).** The `run` alias, hooks before approval and targeted commands outside the instance stay open.

## Consequences

- Ownership lives in server config: a pull request can't move a directory to another instance or hide it from its owner. A directory under an instance's `owned_dirs` is always that instance's.
- A comment reaches one instance, so one command can't change several environments, and the history shows which environment each command targeted.
- New services are picked up without editing `atlantis.yaml`.
- A pull request that touches several environments needs one command per instance, for example `atlantis-dev apply` and `atlantis-prod apply`.
- A directory under no instance's `owned_dirs` is planned by no one. That's intended for directories outside the environments, and a reason to review `owned_dirs` when adding a new top-level directory.
- Prod depends on one opt-in fork feature, instance mode, plus the reviewer gate. Three instances to run, each with its own VCS identity and credentials.
- On Bitbucket Cloud, instances clone to check ownership until `GetFileContent` is implemented. Cloning runs no pull request code.
- `atlantis.yaml` stays portable to upstream Atlantis; only server config uses fork-only keys.
- Adding, renaming or removing an instance means editing `installation.yaml` and redeploying every instance, since each checks the whole map at startup.
- Two servers deployed from the same entry with the same identity aren't caught: they act as one instance with extra replicas, not as a naming conflict.
- This supersedes ADR 0011.
- Open:
  - commit statuses for pull requests an instance owns nothing in, which required checks may need;
  - API requests: instance mode must apply ownership and the reviewer gate to the API too. Keep the API off on prod until then;
  - approvals given before the latest push: count them only if the VCS resets approvals on new commits, or have the gate ignore them;
  - whether Bitbucket Cloud's API can list a workspace group's members for `CODEOWNERS`;
  - separate plan and apply credentials, since native `env` applies to every step.
