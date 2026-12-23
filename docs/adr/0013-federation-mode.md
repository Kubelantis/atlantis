# 13. Federation mode

Date: 2026-12-23

## Status

Proposed

This ADR stands alone. It covers the same problem as [ADR 0012](0012-per-instance-commands-with-path-owned-autodiscovery.md), so only one of them should be accepted. If this one is, it supersedes 0012.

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
default_instance: default           # optional: owns every directory no other instance owns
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
- Who approves an ownership change is up to the operator and GitHub, for example a different code owner for this file than for the Terraform code. Atlantis doesn't check it. If the file is in the Terraform repository, protect it with its own code owner.
- Instances use only the deployed map, never the copy in a pull request. An ownership change takes effect after it's merged and rolled out, so a pull request can't change who plans or applies it.
- Every instance mounts the whole file and is told where it is with `--instance-config`. A server with `instance` set but no map refuses to start.
- An instance's projects are those in its `owned_dirs`, whether discovered from the pull request's changes or listed in `atlantis.yaml`. It ignores all others. `atlantis.yaml` is optional and never decides ownership.
- An instance is a name and a set of directories. Atlantis attaches no meaning to the name and assumes no order or ranking between instances. The repository only needs directories that separate them.
- `default_instance` is optional and names one instance in the map. It owns its `owned_dirs` plus every directory that matches no other instance's. For that instance `owned_dirs` may be left out. An explicit match always wins, so owners never overlap.
- An instance's own command and commit status name are `atlantis-<name>`, unless its entry sets another.
- An instance refuses to start if its name isn't in the map, if `default_instance` isn't in the map, if two instances share a bot, command or status name, or if any `owned_dirs` overlap. `atlantis validate-instances` runs the same checks in CI, and the Helm chart runs them when it renders.
- Each instance has its own locks, plan store and log store.

### Identity: one GitHub App per instance

- Each instance has its own GitHub App, private key, webhook and webhook secret, and its own cloud role. It posts its own comments and commit statuses.
- A server with `instance` set refuses to start with a GitHub token or credentials for another VCS. The one exception is a placeholder `--gh-user` equal to the instance's `bot`, which lets a new instance open its app setup page.
- At startup the instance calls `GET /app` with its key and refuses to start unless the app is the `bot` in its map entry.

### Commands: the same as a single Atlantis

With `shared_command` set, every instance answers to it as well as to its own name. Without it, an instance answers only to `atlantis-<name>` and `@<app slug>`.

| Comment | What happens |
| --- | --- |
| `atlantis plan` | Each instance plans its own affected projects |
| `atlantis apply` | Each instance applies its own planned projects that meet its apply requirements |
| `atlantis plan` or `apply` with `-d <dir>` or `-p <project>` | The instances that own the target act |
| `atlantis approve_policies`, `unlock`, `cancel` and others | Each instance acts on its own projects, plans and locks |
| `atlantis-<name> <command>` or `@<app slug> <command>` | Only that instance acts |

- **Requirements and policies don't change.** `plan_requirements`, `apply_requirements`, `import_requirements`, policy checks, workflows, hooks and command permissions keep their meaning and settings. Each instance reads them from its own server-side config, so one can be stricter than another.
- **Applying everything at once.** As on a single Atlantis, `atlantis apply` applies everything that is ready, in every instance. An operator who doesn't want that for an instance sets the existing `--disable-apply-all` on it; it then needs `-d` or `-p`.
- **No order between instances.** Instances apply independently and at the same time. `execution_order_group` and `depends_on` work within one instance, as today, but not across instances. Dependencies that cross instances are handled in the Terraform code.
- **Approval stays with GitHub.** Atlantis adds no approver list and doesn't check branch protection or rulesets, which operators manage outside it.
- **Replies.** An instance with nothing to do for a command posts no comment. Help, unknown commands and targets nobody owns get one reply, from the default instance, or from the instance whose name sorts first if there is no default. With a default, every directory has an owner. `atlantis-<name>` with a target that instance doesn't own is refused by that instance.
- An empty mention (`@`) and the `run` alias aren't accepted in federation mode, and no `executable_name` may equal `shared_command`.

### What must change to keep behavior the same

Four things work on a single Atlantis because it sees the whole pull request. Instances get the same result from GitHub:

- **Statuses.** An instance that owns nothing affected sets its plan, policy check and apply statuses to success, with a message saying so. Required checks can then complete.
- **Directories nobody owns.** A single Atlantis plans any Terraform project a pull request changes. With `default_instance` set, the default instance plans projects that no other instance owns. Without it, every instance would report success and the change could merge unplanned. A separate commit status, `atlantis/ownership`, prevents that:
  - One instance sets it on the head commit of every pull request: the default instance, or the instance whose name sorts first if there is no default.
  - It fails if the pull request changes a Terraform project that no instance owns, and that instance comments with the directories. Otherwise it succeeds, so with a default instance it always does.
  - It is worked out again on each pull request event and each `plan` comment without a target. Other plan and apply commands never change it, so a successful plan elsewhere can't hide the failure.
  - It uses normal project discovery, so files that aren't in a project, shared `modules/` directories and paths in that instance's `autodiscover.ignore_paths` don't count.
  - No instance may use `atlantis` as its commit status name.
- **Automerge.** A single Atlantis merges when every project is applied, but an instance sees only its own. It therefore merges only when the apply status of every instance in the map, set by that instance's app, is successful on the head commit, and `atlantis/ownership` is too. It publishes its own apply status before it checks the others, so when two instances finish together, at least one sees that all are done; if both try to merge, the second finds the pull request already merged. A missing status counts as not done, so automerge needs the settings that silence statuses to be off. On GitHub, Atlantis today leaves an old successful apply status in place when a new plan is waiting; in federation mode an instance sets it to pending whenever it has unapplied plans.
- **`mergeable`.** Another instance's pending apply check must not block this one. Each instance gets the other instances' status names from the map and ignores their checks when it evaluates `mergeable`, so operators don't set `--ignore-vcs-status-names` for them. As today, this takes effect only with `--gh-allow-mergeable-bypass-apply`, and matters only when those checks are required on GitHub. `atlantis/ownership` is never ignored.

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

Forwarding is needed only for instances GitHub can't reach. Those have an `address` in the map and their app's webhook turned off.

- An instance that receives an event from GitHub forwards it to the `/federate` endpoint of every instance with an `address`. The recipient decides whether the event concerns it, so it also sets its status on pull requests that don't affect it. Forwarded events are never forwarded again.
- `/federate` has its own listener and requires mTLS with a client certificate that identifies an instance in the map.
- mTLS doesn't make an event trustworthy: any compromised instance has a valid certificate. A forwarded event holds only references, namely the repository, pull request, action, commit and comment ID. The recipient reads the rest from GitHub with its own app, and checks the pull request's state and head commit. For a command, it also checks that the comment is on that pull request, is unedited and comes from a user allowed to run it.
- A forwarded event without a comment can only plan, or clean up after a closed pull request.
- Several instances may forward the same event. The recipient handles each comment once, and each pull request action for a commit once within a short window. Its replicas share that record.
- Forwarding is retried. If it still fails, the sender logs it, and the first instance by name without an `address` comments that the private instance couldn't be reached.

### Order of work

1. The installation map, its checks and `validate-instances`.
2. GitHub App identity at startup.
3. Ownership of projects, locks and pull request cleanup.
4. Statuses, `atlantis/ownership`, automerge and `mergeable` across instances.
5. Clone skipping.
6. The shared command. Operators turn it on only after the old shared server is retired, because that server answers to `atlantis` too.
7. The Helm chart and setup guide.
8. Forwarding, only once a deployment needs a private instance.

A Kubernetes operator to manage instances, certificates and map rollout is later work with its own ADR. Federation mode works with the Helm chart alone.

### Alternatives considered

- **A central hub that receives webhooks and sends out jobs.** One webhook and one combined comment, but every instance depends on it, and it needs a job protocol and queue.
- **Read-only federation, as in Prometheus.** A central server collects status from every instance. It gives one view, but doesn't deliver events or share a command. It can be added later.
- **One GitHub App for every instance.** Instances couldn't be told apart, and one leaked key would cover all of them.
- **Bot accounts and access tokens, or other VCSs.** Tokens are long-lived and tied to an account rather than to one installation. Other VCSs have no equivalent of a GitHub App, with its own webhook, key and short-lived tokens.
- **Special rules for federation mode**, such as refusing `atlantis apply` when several instances are affected, ordering applies between instances, or checking approval before hooks. They make commands behave differently from a single Atlantis, and `--disable-apply-all` already covers the first. Terraform code can express dependencies.
- **Per-instance commands only (ADR 0012).** Safe, but engineers have to know the instances and repeat commands.
- **Ownership in `atlantis.yaml`.** Atlantis reads that file from the open pull request, so a change would take effect before anyone approved it: a pull request could move a project to another instance, or hide it from its owner.
- **Forward every event through one instance's webhook.** The others would then depend on that instance, although GitHub can reach them directly.

## Consequences

- Code planned by one instance never has another instance's credentials, and an open pull request can't change which instance owns a directory. An instance's own plans still run pull request code with its credentials, after its plan requirements pass.
- A new service in an owned directory is picked up without configuration. Without a default instance, a Terraform project in no instance's `owned_dirs` fails `atlantis/ownership` until its directory is added to the map or to `ignore_paths` and that is rolled out. Operators should make this check required on GitHub; otherwise the failure is visible but doesn't stop a merge. After the rollout, a new commit or an `atlantis plan` comment runs it again.
- With a default instance, a pull request can add a directory anywhere outside the other instances' and have it planned with the default instance's credentials. Give the default the least privileged credentials and `plan_requirements: [approved]`. A directory left out of the map by mistake also goes to the default instead of failing.
- Engineers use Atlantis as they do today. They don't need to know how many instances there are.
- One `atlantis apply` can change several accounts or clouds, as on a single Atlantis. Each instance relies on its own apply requirements and, if wanted, `--disable-apply-all`.
- If one instance's apply fails, the others still apply. Projects that must be applied in order belong in the same instance, or have the dependency handled in Terraform code.
- As today, a pull request is planned when it's opened or updated. If an instance requires approval to plan, it reports the unmet requirement, and someone comments `atlantis plan` after approval.
- As today, pre-workflow hooks run in a clone of the pull request before requirements are checked. On an instance with sensitive credentials, hooks must not run code from the pull request.
- An instance that is down affects only its own projects, which wait for it: no other instance has its cloud role. Automerge waits too, and if it is the instance that sets `atlantis/ownership`, new pull requests wait for that check. High availability comes from replicas of the same instance behind its own domain.
- GitHub doesn't redeliver failed webhooks by itself. Recovering events missed while an instance was down is separate work, for example by asking GitHub to redeliver them at startup.
- Clone skipping doesn't see projects that exist only in an `atlantis.yaml` generated by a pre-workflow hook.
- Project names come from the pull request's `atlantis.yaml`, so a pull request can change which instance `-p` reaches. The directory still decides ownership, and the owner's approval requirements still apply.
- Instances need the same map. To move a directory between instances, release its locks and plans, remove it from the old owner's `owned_dirs`, roll that out everywhere, and then add it to the new owner. Without a default instance, nobody owns it in between, so nothing runs twice, and pull requests that change it fail `atlantis/ownership`. With a default instance, the old owner and the default can both act on it while the map rolls out, so don't plan or apply it until the move is finished.
- Results still arrive as one comment and one set of statuses per instance.
- Operators manage one GitHub App per instance. Forwarding adds certificates and network access between instances.
- Bitbucket, GitLab, Gitea and Azure DevOps can't use federation mode.
- It works on every GitHub plan. Enforcing reviews on private repositories needs GitHub Pro for a personal account, or Team or higher for an organization.
- Existing deployments don't change unless they set `instance`.
- Open:
  - API requests must follow the same ownership and approval rules. Until they do, keep the API off in federation mode. They aren't forwarded.
  - Plan and apply share one set of cloud credentials in each instance.
