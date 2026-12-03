# Path-owned Atlantis instances

Path-owned instance mode lets independently deployed Atlantis installations serve different directories in the same repository. Ownership is operator-controlled: repository contributors cannot assign a project to an instance.

Each installation is still active and ingress-capable. Within an installation, normal replica coordination, parallel plan/apply settings, and project execution ordering are unchanged.

## Installation map

Mount the same validated map into every installation:

```yaml
instances:
  dev:
    owned_dirs: ['^envs/dev(?:/|$)']
    bot: dev-atlantis
    approvers: ['1001', '1002']
  prod:
    owned_dirs: ['^envs/prod(?:/|$)', '^shared/prod(?:/|$)']
    bot: prod-atlantis
    approvers: ['2001']
```

`owned_dirs` entries are anchored regular expressions over normalized repository-relative project directories. The validator rejects invalid names, duplicate identities, and ownership expressions whose literal prefixes overlap or cannot be proven disjoint. `approvers` contains immutable VCS account IDs, not usernames.

Validate the file before rollout:

```bash
atlantis validate-instances instances.yaml
```

Select one entry in that installation's server-side repo configuration and point the server at the map:

```yaml
instance: prod
repos:
  - id: github.com/acme/infrastructure
```

```bash
atlantis server --repo-config=/etc/atlantis/repos.yaml \
  --instance-config=/etc/atlantis/instances.yaml
```

Unless overridden in the map, instance `prod` derives executable name `atlantis-prod` and status prefix `atlantis/prod`. Commands must use the exact executable name; the shared `run` alias is disabled in instance mode.

Autodiscovery addresses the automatic plan to the configured executable, such as `atlantis-prod plan`, as an internal command. The receiving instance checks the executable before running ownership preflight or hooks. The webhook itself supplies no command text.

## Webhooks and required statuses

Install each instance's VCS app or bot on the repository and send repository webhooks to every installation. The authenticated bot identity must equal that instance's `bot` entry. Each installation ignores foreign-only work before hooks or project execution.

Configure branch protection for the per-instance status names that the repository requires, for example `atlantis/dev/plan` and `atlantis/prod/plan`. Do not leave the legacy shared `atlantis/plan` status required after the migration.

When autoplan finds no affected projects for an instance, that instance posts successful `0/0` statuses on the PR head without running hooks or project commands. Keep autoplan enabled and leave `--silence-vcs-status-no-plans` and `--silence-vcs-status-no-projects` off for instances whose statuses are required.

## Approval gates

When an instance declares `approvers`, the existing `approved` command requirement accepts only a current-head approval from one of those immutable account IDs and never counts the pull-request author.

The strict `approved` and `code_owners` gates require the provider response to identify the commit reviewed. GitHub and Gitea supply it in review records, and Bitbucket Server/Data Center uses `lastReviewedCommit` when available. The GitLab, Bitbucket Cloud, and Azure DevOps approval responses currently used by Atlantis do not supply that evidence, so their approvals cannot satisfy these gates. The legacy `approved` requirement without an instance approver list still uses the provider's normal approval status.

`code_owners` can be used in plan, apply, or import requirements:

```yaml
plan_requirements: [approved, code_owners]
apply_requirements: [approved, code_owners, undiverged]
```

Atlantis reads CODEOWNERS from the base branch, checks every matched modified file, supports user and team/group owners where the VCS membership API is available, and fails closed on missing files or provider errors. The gate runs before executable pre-workflow hooks.

## Helm chart

The chart's `instanceConfig` value writes `/etc/atlantis/instances.yaml` and sets `ATLANTIS_INSTANCE_CONFIG`. Select the instance in `repoConfig`:

```yaml
repoConfig: |
  instance: prod
  repos:
    - id: github.com/acme/infrastructure

instanceConfig: |
  instances:
    prod:
      owned_dirs: ['^envs/prod(?:/|$)']
      bot: prod-atlantis
```

Leaving `instanceConfig` empty preserves legacy chart rendering.

## API requests

Plan, apply, drift detection, and remediation requests may include `"instance": "prod"`. A supplied name that differs from the selected instance returns HTTP 400; a foreign path returns HTTP 403. Omitting the field remains compatible, but path ownership is still enforced.

## Rollout and rollback

1. Validate the installation map and confirm every existing project path has exactly one intended owner.
2. Create distinct bot/app identities and webhook deliveries for each instance.
3. Deploy instances without making their new statuses required; exercise dev-only, prod-only, shared-module, targeted, broad, and close/unlock flows.
4. Make the per-instance statuses required, then remove the legacy shared status requirement.

To roll back, first restore the legacy shared status requirement and route webhooks to one installation. Remove the top-level `instance` selection and `--instance-config`/`instanceConfig`, then restart that installation. Legacy mode does not filter projects or change command/status names.

