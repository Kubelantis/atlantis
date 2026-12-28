# 13. Federation mode

Date: 2026-12-23

## Status

Proposed

Supersedes [ADR 0012](0012-per-instance-commands-with-path-owned-autodiscovery.md). This ADR stands alone and can be read without it.

## Context

A Terraform mono-repo often covers several cloud providers, accounts, regions or environments, and is usually served by one Atlantis that holds credentials for all of them. `terraform plan` runs code from the pull request, for example through `data "external"`, so anyone who can open a pull request can run code with every one of those credentials.

Running several Atlantis instances, each with only the credentials it needs, makes the cloud account or role the security boundary. How to split them is the operator's choice: by provider (AWS, GCP), account ID, region, environment, team, or a mix. But servers that share a repository don't work together today:

- **Everyone answers.** GitHub delivers each event to every server's webhook, and every server accepts the `run` alias besides its own name. Giving each server its own command avoids that, but engineers must then know which server owns a directory and repeat commands for each server.
- **Nobody owns directories.** A server plans any project it finds, and `plan -d <dir>` works for any directory. Ownership set in `atlantis.yaml` could be changed by the pull request itself.
- **Identity is weak.** A server configured with another server's token works, because nothing checks who the token belongs to.
- **Work is repeated.** Every server can clone a pull request only to find that it has nothing to do.
- **Private servers get nothing.** A server GitHub can't reach, such as one in a closed network, receives no events.

## Decision

In federation mode, independent instances serve one repository and behave like one Atlantis to engineers. Approval, plan, apply, policy checks and the other commands work as they do on a single Atlantis; each instance runs them for the directories it owns. There is no central server. GitHub is the source of truth: each instance reads the pull request, commit, comment and approvals from GitHub and decides for itself what to do.

Federation mode is optional. It's on when the server-side `repos.yaml` names the server's entry in the installation map, for example `instance: aws-prod`. A server without `instance` keeps every VCS and behaves as today. Repositories served by a single instance don't need it.

```yaml
# installation.yaml: the same file for every instance, changed by reviewed pull requests
shared_command: atlantis            # optional
default_instance: default           # required: owns every directory no other instance owns
automerge: { enabled: true }       # optional, off by default: the same for every instance
instances:
  aws-prod: { owned_dirs: ['^aws/111111111111/'], bot: atlantis-aws-prod }   # by account
  aws-eu:   { owned_dirs: ['^aws/222222222222/eu-west-1/'], bot: atlantis-aws-eu }   # by account and region
  gcp:                                                                        # by provider
    owned_dirs: ['^gcp/']
    bot: atlantis-gcp
    address: https://atlantis-gcp.internal:8443   # only if GitHub can't reach it
  default:  { bot: atlantis-default }                                         # low-privilege catch-all
```

### Installation map and ownership

- One file, the installation map, describes every instance. Ownership is changed like any other configuration: by a pull request to this file. It can live in a separate deployment repository or in the Terraform repository, whichever suits the setup.
- Who approves an ownership change is up to the operator and GitHub, for example a different code owner for this file than for the Terraform code. Atlantis relies on GitHub for that and doesn't check it. If the file is in the Terraform repository, protect it with its own code owner.
- Instances use only the deployed map, never the copy in a pull request. An ownership change takes effect after it's merged and rolled out, so a pull request can't change who plans or applies it.
- Every instance mounts the whole file and is told where it is with `--instance-config`. A server with `instance` set but no map refuses to start.
- An instance's projects are those in its `owned_dirs`, whether discovered from the pull request's changes or listed in `atlantis.yaml`. It ignores all others. `atlantis.yaml` is optional and never decides ownership.
- An instance is a name and a set of directories. Atlantis attaches no meaning to the name and assumes no order or ranking between instances. The repository only needs directories that separate them.
- `owned_dirs` are regular expressions matched against a project's directory with a trailing slash, so `^gcp/` covers `gcp` itself as well as `gcp/network`.
- `default_instance` is required and names one instance in the map. It owns its `owned_dirs`, if it has any, plus every directory that matches no other instance's, so every directory has exactly one owner. An explicit match always wins. GitHub must be able to reach it, so it can't have an `address`.
- An instance's own command and commit status name are `atlantis-<name>`, unless its entry sets another.
- An instance refuses to start if its name isn't in the map, if `default_instance` is missing, isn't in the map or has an `address`, if two instances share an account, command or status name, or if any `owned_dirs` overlap. `atlantis validate-instances` runs the same checks in CI. The Helm chart runs most of them when it renders, but Helm templates can't detect `owned_dirs` that overlap.
- Instances don't compare their maps, so each publishes a SHA-256 hash of its own, as a metric and in `/healthz`, `/readyz` and `/status`. Operators can alert on instances that differ, for example after an incomplete rollout. `atlantis validate-instances` prints the hash to expect. It covers the parsed map, so comments, formatting and order don't change it.
- Each instance has its own locks, plan store and log store. Stores can share a bucket: unless a prefix is set, an instance keeps its plans under `atlantis/<name>/plans` and its job logs under `atlantis/<name>/job-logs`.

### Identity: one GitHub account per instance

- Each instance has its own GitHub account, webhook and webhook secret, and its own cloud role. The account is a GitHub App, or a machine user with a token. An app is the recommended choice: its tokens are short-lived, it reaches only the repositories it's installed on, and it has its own webhook. It posts its own comments and commit statuses.
- The map entry says which one it is: `bot` for an app's slug, or `user` for a username. It has exactly one of them, because a user can have the same name as an app and could otherwise pass for it.
- A server with `instance` set refuses to start with the other kind of credentials, or with credentials for another VCS. The one exception is a placeholder `--gh-user` equal to the instance's `bot`, which lets a new instance open its app setup page.
- At startup the instance calls `GET /app` with its key, or `GET /user` with its token, and refuses to start unless the answer is the `bot` or `user` in its map entry.

### Commands: the same as a single Atlantis

With `shared_command` set, every instance answers to it as well as to its own name. Without it, an instance answers only to `atlantis-<name>` and a mention of its account, `@<app slug>` or `@<user>`.

| Comment | What happens |
| --- | --- |
| `atlantis plan` | Each instance plans its own affected projects |
| `atlantis apply` | Each instance applies its own planned projects that meet its apply requirements |
| `atlantis plan` or `apply` with `-d <dir>` or `-p <project>` | The instances that own the target act |
| `atlantis approve_policies`, `unlock`, `cancel` and others | Each instance acts on its own projects, plans and locks |
| `atlantis import` or `state rm` with `-d <dir>` or `-p <project>` | The instance that owns the target acts. Without a directory or project the shared command is refused, and `-p` must be an exact name, because several instances could otherwise change their state for the same resource |
| `atlantis-<name> <command>` or `@<account> <command>` | Only that instance acts |

- **Requirements and policies don't change.** `plan_requirements`, `apply_requirements`, `import_requirements`, policy checks, workflows, hooks and command permissions keep their meaning and settings. Each instance reads them from its own server-side config, so one can be stricter than another.
- **Applying everything at once.** As on a single Atlantis, `atlantis apply` applies everything that is ready, in every instance. An operator who doesn't want that for an instance sets the existing `--disable-apply-all` on it; it then needs `-d` or `-p`.
- **No order between instances.** Instances apply independently and at the same time. `execution_order_group` and `depends_on` work within one instance, as today, but not across instances. Dependencies that cross instances are handled in the Terraform code.
- **Approval and code owners stay with GitHub.** GitHub decides who must review, including code owners, and Atlantis relies on its answer through `approved` and `mergeable`. Atlantis adds no approver list, doesn't read `CODEOWNERS`, and doesn't check branch protection or rulesets, which operators manage outside it.
- **Replies.** An instance with nothing to do for a command posts no comment. Help and unknown commands get one reply, from the default instance. If no project in `atlantis.yaml` has the name given with `-p`, the default instance replies with an error, such as `instance not found: no instance owns a project named "vpc-prd"`, and nothing runs. `atlantis-<name>` with a target that instance doesn't own is refused by that instance.
- **Instances don't take commands from each other.** An instance ignores commands in comments written by the account of any instance in the map, its own included. Today Atlantis accepts a command from any commenter unless `--gh-team-allowlist` is set, so a compromised instance could otherwise comment `atlantis apply` and have the others run it.
- An empty mention (`@`) and the `run` alias aren't accepted in federation mode, and no `executable_name` may equal `shared_command`.

### What must change to keep behavior the same

Four things work on a single Atlantis because it sees the whole pull request. Instances get the same result from GitHub:

- **Statuses.** An instance that owns nothing affected sets its plan, policy check and apply statuses to success, with a message saying so. Required checks can then complete.
- **Directories nobody listed.** A single Atlantis plans any Terraform project a pull request changes. Here the default instance plans those that no other instance lists, so none can merge unnoticed. Directories that shouldn't be planned go in its existing `autodiscover.ignore_paths`.
- **Automerge.** A single Atlantis merges when every project is applied, but an instance sees only its own. After an apply, an instance publishes its own statuses first and then merges only if, on the head commit, the plan, policy check and apply statuses of every instance in the map are successful.
  - One policy, `automerge` in the installation map, applies to all instances: whether to merge, the merge method, and a label that prevents it. Any instance can be the last to finish, so settings per instance would make the result depend on which one that is. An instance refuses to start with the matching flags, and ignores `automerge` in `atlantis.yaml`, which a pull request can change. The options for a single `atlantis apply` comment keep working.
  - A status counts only if the right account set it: the `bot` or `user` of the instance it belongs to. A status from anyone else, or a missing one, counts as not done. Automerge therefore needs the settings that silence statuses to be off, and an instance without policy checks reports them as successful.
  - On GitHub, Atlantis today leaves an old successful apply status in place when a new plan is waiting or has failed. In federation mode an instance sets it to pending whenever any of its projects isn't applied.
  - Because each instance publishes before it checks, at least one of two that finish together sees that all are done. If both try to merge, the second finds the pull request already merged.
  - A command that can make a successful status wrong (`plan`, `apply`, `approve_policies`, `import`, `state rm`, `unlock` or discarding a plan) first sets that status to pending, and changes nothing if GitHub rejects the update. The merging instance reads the statuses right before it merges. GitHub can't do both in one step, so a command that starts in the same moment can be missed, unless the checks are required on GitHub.
- **`mergeable`.** Instances whose apply checks are required on GitHub would wait for each other forever. So an instance ignores the other instances' apply checks, as it already ignores its own, and nothing else: another instance's failed or pending plan or policy check still blocks, as it would on a single Atlantis.
  - The names come from the map. `--ignore-vcs-status-names` isn't used for this, because it ignores all of a server's checks, including failed plans. An instance refuses to start if that flag names an instance in the map.
  - As today, this takes effect only with `--gh-allow-mergeable-bypass-apply`, and matters only when those checks are required on GitHub.

### Example: a stricter instance

The settings are the existing ones, in that instance's `repos.yaml`:

```yaml
instance: aws-prod
repos:
- id: github.com/acme/infra
  plan_requirements:  [approved]
  apply_requirements: [approved, mergeable, undiverged]
  allowed_overrides:  []
```

Two existing flags go with it:

- `--gh-allow-mergeable-bypass-apply` is needed when `mergeable` is an apply requirement and apply checks are required on GitHub. Without it, GitHub reports the pull request as blocked until the apply check passes, so the apply can never start. It's off by default.
- `--disable-apply-all` is optional. It makes this instance require a target for each apply.

### Skipping the clone

For pull request events and `plan` comments without a target, an instance first reads the changed files and `atlantis.yaml` from GitHub. It skips the clone and hooks only if every changed file belongs to another instance and none matches `when_modified` of a project it owns. It clones if it can't read them completely, or if it discovers module dependencies or tool projects such as Terragrunt's, because that needs the files.

### Private instances: optional forwarding

Forwarding is needed only for instances GitHub can't reach. Those have an `address` in the map and their webhook turned off.

- An instance that receives an event from GitHub forwards it to the `/federate` endpoint of every instance with an `address`. The recipient decides whether the event concerns it, so it also sets its status on pull requests that don't affect it. Forwarded events are never forwarded again.
- `/federate` has its own listener and requires mTLS with a client certificate that identifies an instance in the map.
- mTLS doesn't make an event trustworthy: any compromised instance has a valid certificate. A forwarded event holds only references, namely the repository, pull request, action, commit and comment ID. The recipient reads the rest from GitHub with its own account, and checks the pull request's state and head commit. For a command, it also checks that the comment is on that pull request, is unedited, comes from a user allowed to run it and wasn't written by an instance's account.
- A real comment could also be held back and delivered after the pull request has changed. The recipient refuses a comment that is more than a few minutes old, or that was made before the current head commit reached the pull request. It uses GitHub's times for both, not the date in the commit, which its author can set.
- A forwarded event without a comment can only plan, or clean up after a closed pull request.
- Several instances may forward the same event. The recipient handles each comment once, and each pull request action for a commit once within a short window. Its replicas share that record.
- Forwarding is retried. If it still fails, the sender logs it, and the default instance comments that the private instance couldn't be reached.

### Order of work

1. The installation map, its checks and `validate-instances`.
2. GitHub identity at startup.
3. Ownership of projects, locks and pull request cleanup.
4. Statuses, automerge and `mergeable` across instances.
5. Clone skipping.
6. The shared command. Operators turn it on only after the old shared server is retired, because that server answers to `atlantis` too.
7. The Helm chart and setup guide.
8. Forwarding, only once a deployment needs a private instance.

A Kubernetes operator to manage instances, certificates and map rollout is later work with its own ADR. Federation mode works with the Helm chart alone.

### Alternatives considered

- **A central hub that receives webhooks and sends out jobs.** One webhook and one combined comment, but every instance depends on it, and it needs a job protocol and queue.
- **Read-only federation, as in Prometheus.** A central server collects status from every instance. It gives one view, but doesn't deliver events or share a command. It can be added later.
- **One GitHub account for every instance.** Instances couldn't be told apart, and one leaked key or token would cover all of them.
- **GitHub Apps only.** Some organizations can't create an app for each instance. Tokens are long-lived and often reach more than one repository, so an app stays the recommended choice, but a machine user also identifies an instance.
- **Other VCSs.** Each needs its own way to read who set a status, whether a pull request is merged and which checks block it. They can be added when a deployment needs one.
- **Special rules for federation mode**, such as refusing `atlantis apply` when several instances are affected, ordering applies between instances, or checking approval before hooks. They make commands behave differently from a single Atlantis, and `--disable-apply-all` already covers the first. Terraform code can express dependencies.
- **Per-instance commands only (ADR 0012).** Safe, but engineers have to know the instances and repeat commands.
- **An optional default instance, with a check that fails for unlisted directories.** It would be a separate status that one instance reports for all, with its own rules for who sets it and what it ignores. Giving every directory an owner is simpler.
- **Ownership in `atlantis.yaml`.** Atlantis reads that file from the open pull request, so a change would take effect before anyone approved it: a pull request could move a project to another instance, or hide it from its owner.
- **Forward every event through one instance's webhook.** The others would then depend on that instance, although GitHub can reach them directly.

## Consequences

- Code planned by one instance never has another instance's credentials, and an open pull request can't change which instance owns a directory. An instance's own plans still run pull request code with its credentials, after its plan requirements pass.
- A new service in an owned directory is picked up without configuration.
- A pull request can add a directory that no instance lists and have it planned with the default instance's credentials. Give the default the least privileged credentials and `plan_requirements: [approved]`. A directory left out of the map by mistake also goes to the default, where its plan should fail for lack of access.
- Engineers use Atlantis as they do today. They don't need to know how many instances there are.
- One `atlantis apply` can change several accounts or clouds, as on a single Atlantis. Each instance relies on its own apply requirements and, if wanted, `--disable-apply-all`.
- If one instance's apply fails, the others still apply. Projects that must be applied in order belong in the same instance, or have the dependency handled in Terraform code.
- As today, a pull request is planned when it's opened or updated. If an instance requires approval to plan, it reports the unmet requirement, and someone comments `atlantis plan` after approval.
- As today, pre-workflow hooks run in a clone of the pull request before requirements are checked. On an instance with sensitive credentials, hooks must not run code from the pull request.
- When an instance is down, its projects wait for it: no other instance has its cloud role. Automerge waits too, and if its plan check is required on GitHub, so do applies in other instances that require `mergeable`. High availability comes from replicas of the same instance behind its own domain.
- GitHub doesn't redeliver failed webhooks by itself. Recovering events missed while an instance was down is separate work, for example by asking GitHub to redeliver them at startup.
- Clone skipping doesn't see projects that exist only in an `atlantis.yaml` generated by a pre-workflow hook.
- Project names come from the pull request's `atlantis.yaml`, so a pull request can change which instance `-p` reaches. The directory still decides ownership, and the owner's approval requirements still apply.
- Instances need the same map. While a change to it rolls out, two instances may both act on a directory that is changing owner. Release that directory's locks and plans first, and don't plan or apply it until the rollout is finished.
- A compromised instance can't command the others, but it still has its own account's GitHub permissions, which include approving pull requests, setting statuses and, with write access to `Contents`, pushing commits. Protect the other instances' directories with required code owner review, don't make an instance's account a code owner, dismiss approvals when new commits arrive, and pin required checks to their apps where they have one. A check of an instance with a token can't be pinned to it.
- Code owner review protects applies that require `mergeable`, but not plans: `plan_requirements: [approved]` accepts any approving review, also one by an instance's account. Atlantis adds no check of its own for this. Without automerge, give the accounts read-only access to `Contents`, so that a compromised instance can't push code for the others to plan. With automerge they need write access and this risk remains, so limit the credentials used for plans.
- If a private instance can't be reached for longer than those few minutes, the command must be commented again.
- Automation that comments commands needs its own GitHub identity, not an instance's account.
- Results still arrive as one comment and one set of statuses per instance.
- Operators manage one GitHub App or machine user per instance. A machine user can take up a paid seat, and its webhook is added to the repository by hand. Forwarding adds certificates and network access between instances.
- Bitbucket, GitLab, Gitea and Azure DevOps can't use federation mode.
- Don't use `mergeable` as a plan requirement when plan checks are required on GitHub: the plan would wait for its own check and never start.
- It works on every GitHub plan. Enforcing reviews and required checks is left to GitHub; on private repositories that needs GitHub Pro for a personal account, or Team or higher for an organization. Atlantis adds nothing to replace it.
- Existing deployments don't change unless they set `instance`.
- Open:
  - API requests must follow the same ownership and approval rules. Until they do, keep the API off in federation mode. They aren't forwarded.
  - Plan and apply share one set of cloud credentials in each instance.
