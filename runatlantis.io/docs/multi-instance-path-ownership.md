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
  prod:
    owned_dirs: ['^envs/prod(?:/|$)', '^shared/prod(?:/|$)']
    bot: prod-atlantis
```

`owned_dirs` entries are anchored regular expressions over normalized repository-relative project directories. The validator rejects invalid names, duplicate identities, and ownership expressions whose literal prefixes overlap or cannot be proven disjoint.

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

## Native VCS requirements

Instance mode uses Atlantis's existing `approved`, `mergeable`, and `undiverged` requirements. Instance mode checks the configured plan requirements before hooks and executable tool discovery. It blocks execution if required PR state is unavailable or the PR has changed during preflight.

```yaml
plan_requirements: [approved, mergeable]
apply_requirements: [approved, mergeable, undiverged]
import_requirements: [approved, mergeable, undiverged]
```

Configure Code Owner approval and approval dismissal after new commits in the VCS. For GitHub, use branch protection or a ruleset. For GitLab Premium or Ultimate, protect the target branch and require Code Owner approval. Bitbucket Cloud CODEOWNERS assigns reviewers, and its existing Atlantis mergeability check only detects conflicts. A native Bitbucket merge check is needed to enforce owner approval at merge time.

Check whether a required Atlantis status blocks the provider's mergeability result before enabling `mergeable` for plan. A check that depends on the plan itself can prevent the first plan from running.

An authorized `atlantis-<instance> unlock` releases only that instance's locks, based on the stored project paths. It can release old locks after the PR diff changes and does not need plan approval or run workflow hooks.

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

An instance with `approved` or `mergeable` plan requirements needs a real PR for the native state check. A non-PR API request cannot satisfy those requirements.

## Rollout and rollback

1. Validate the installation map and confirm every existing project path has exactly one intended owner.
2. Create distinct bot/app identities and webhook deliveries for each instance.
3. Deploy instances without making their new statuses required; exercise dev-only, prod-only, shared-module, targeted, broad, and close/unlock flows.
4. Make the per-instance statuses required, then remove the legacy shared status requirement.

To roll back, first restore the legacy shared status requirement and route webhooks to one installation. Remove the top-level `instance` selection and `--instance-config`/`instanceConfig`, then restart that installation. Legacy mode does not filter projects or change command/status names.

