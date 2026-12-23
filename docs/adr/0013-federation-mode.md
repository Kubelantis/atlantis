# 13. Federation mode

Date: 2026-12-23

## Status

Proposed

This ADR stands alone. It covers the same problem as [ADR 0012](0012-per-instance-commands-with-path-owned-autodiscovery.md), so only one of them should be accepted. If this one is, it supersedes 0012.

## Context

A Terraform mono-repo with dev, staging and prod environments is usually served by one Atlantis, which holds credentials for all of them. `terraform plan` runs code from the pull request, for example through `data "external"`, so anyone who can open a pull request can run code with prod credentials.

Running one Atlantis per environment, each with its own cloud role, makes the cloud account the security boundary. But servers that share a repository don't work together today:

- **Everyone answers.** GitHub delivers each event to every server's webhook, and every server accepts the `run` alias besides its own name. Giving each server its own command avoids that, but engineers must then know which server owns a directory and repeat commands for each environment.
- **Nobody owns directories.** A server plans any project it finds, and `plan -d <dir>` works for any directory. Ownership set in `atlantis.yaml` could be changed by the pull request itself.
- **Hooks run before approval.** Pre-workflow hooks run code from the pull request with the server's credentials before any requirement is checked.
- **Identity is weak.** A dev token configured on the prod server works, because nothing checks who the token belongs to.
- **Work is repeated.** Every server can clone a pull request only to find that it has nothing to do.
- **Private servers get nothing.** A server GitHub can't reach, such as prod in a closed network, receives no events.

## Decision

In federation mode, independent instances serve one repository and behave like one Atlantis to engineers. There is no central server. GitHub is the source of truth: each instance reads the pull request, commit, comment and approvals from GitHub and decides for itself what to do.

Federation mode is optional. It's on when the server-side `repos.yaml` names the server's entry in the installation map, for example `instance: prod`. A server without `instance` keeps every VCS and behaves as today. Separate repositories per environment don't need it.

```yaml
# installation.yaml: operator-owned, the same file for every instance
shared_command: atlantis            # optional
instances:
  dev:  { owned_dirs: ['^envs/dev/'],  bot: atlantis-dev }
  prod:
    owned_dirs: ['^envs/prod/']
    bot: atlantis-prod
    address: https://atlantis-prod.internal:8443   # only if GitHub can't reach it
```

### Installation map and ownership

- One operator-owned file describes every instance. It lives in the deployment repository, never in the Terraform repository, so a pull request can't change it. Every instance mounts the whole file.
- An instance's projects are those in its `owned_dirs`, whether discovered from the pull request's changes or listed in `atlantis.yaml`. It ignores all others. `atlantis.yaml` is optional and never decides ownership.
- An instance's own command and commit status name are `atlantis-<name>`, unless its entry sets another.
- An instance refuses to start if its name isn't in the map, if two instances share a bot, command or status name, or if any `owned_dirs` overlap. `atlantis validate-instances` runs the same checks in CI, and the Helm chart runs them when it renders.
- Each instance has its own locks, plan store and log store.

### Identity: one GitHub App per instance

- Each instance has its own GitHub App, private key, webhook and webhook secret, and its own cloud role. It posts its own comments and commit statuses.
- A server with `instance` set refuses to start with a GitHub token or credentials for another VCS. The one exception is a placeholder `--gh-user` equal to the instance's `bot`, which lets a new instance open its app setup page.
- At startup the instance calls `GET /app` with its key and refuses to start unless the app is the `bot` in its map entry.

### Approval before any code runs

- An instance checks its configured `plan_requirements`, such as `approved` and `mergeable`, before it runs hooks, tool discovery or plans. If it can't read their state from GitHub, nothing runs.
- Atlantis uses GitHub's own approval results. It adds no approver list and doesn't parse `CODEOWNERS`.
- Operators manage branch protection or rulesets outside Atlantis, and Atlantis neither checks nor requires them.

### Commands: one for all instances

With `shared_command` set, every instance answers to it as well as to its own name:

| Comment | Who acts |
| --- | --- |
| `atlantis plan` | Every instance, each for its own affected projects |
| `atlantis plan -d <dir>` or `-p <project>` | The instances that own the target |
| `atlantis apply -d <dir>` or `-p <project>` | The one instance that owns the target |
| `atlantis apply`, one instance affected | That instance |
| `atlantis apply`, several affected or not certain | Nobody; one reply lists the exact commands to use |
| `atlantis cancel` | Every instance, each for its own work |
| `atlantis-<name> <command>` or `@<app slug> <command>` | That instance |

- Every other command that changes state, plans, locks or policy approvals follows the `apply` rows. If its target matches several instances, it's refused. `unlock` takes no target, so when several instances are affected it needs `atlantis-<name> unlock`.
- `atlantis-<name>` with a target that instance doesn't own is refused by that instance.
- Other refusals, help, unknown commands and targets nobody owns get one reply, always from the instance whose name sorts first in the map. Every other instance stays silent.
- An empty mention (`@`) and the `run` alias are never accepted, and no `executable_name` may equal `shared_command`.

### Which instances are affected

Every instance works this out the same way, from the map, the pull request's changed files and `atlantis.yaml` at its head:

- An instance is affected if a changed file is in its `owned_dirs`, or matches `when_modified` of a project listed there. A renamed file counts at both paths.
- The result is not certain if a changed file is in no instance's `owned_dirs`, such as a shared module, or if the changed files or `atlantis.yaml` can't be read completely.

The result is used in three places:

- **Commands without a target**, as in the table above.
- **Skipping the clone.** For pull request events and `plan` comments without a target, an instance that is certainly not affected runs no clone or hooks. Its commit statuses succeed with a message that it owns nothing affected, so required checks can complete. An instance that discovers module dependencies or tool projects, such as Terragrunt's, always clones, because it needs the files.
- **Automerge.** An instance sees only its own plans, so it could merge while another environment is still unapplied. In federation mode it automerges only when it's certain that it is the only instance affected.

### Private instances: optional forwarding

Forwarding is needed only for instances GitHub can't reach. Those have an `address` in the map and their app's webhook turned off.

- An instance that receives an event from GitHub forwards it to the `/federate` endpoint of every instance with an `address`. The recipient decides whether the event concerns it, so it also sets its status on pull requests that don't affect it. Forwarded events are never forwarded again.
- `/federate` has its own listener and requires mTLS with a client certificate that identifies an instance in the map.
- mTLS doesn't make an event trustworthy: a compromised dev instance has a valid certificate. A forwarded event holds only references, namely the repository, pull request, action, commit and comment ID. The recipient reads the rest from GitHub with its own app, and checks the pull request's state and head commit. For a command, it also checks that the comment is on that pull request, is unedited and comes from a user allowed to run it.
- A forwarded event without a comment can only plan, or clean up after a closed pull request.
- Several instances may forward the same event. The recipient handles each comment once, and each pull request action for a commit once within a short window. Its replicas share that record.
- Forwarding is retried. If it still fails, the sender logs it, and the first instance by name without an `address` comments that the private instance couldn't be reached.

### Order of work

1. The installation map, its checks and `validate-instances`.
2. GitHub App identity at startup.
3. Ownership of projects, locks and pull request cleanup.
4. Approval before hooks, tool discovery and plans.
5. Affected instances, with statuses, automerge and clone skipping.
6. The shared command. Operators turn it on only after the old shared server is retired, because that server answers to `atlantis` too.
7. The Helm chart and setup guide.
8. Forwarding, only once a deployment needs a private instance.

A Kubernetes operator to manage instances, certificates and map rollout is later work with its own ADR. Federation mode works with the Helm chart alone.

### Alternatives considered

- **A central hub that receives webhooks and sends out jobs.** One webhook and one combined comment, but every environment depends on it, and it needs a job protocol and queue.
- **Read-only federation, as in Prometheus.** A central server collects status from every instance. It gives one view, but doesn't deliver events or share a command. It can be added later.
- **One GitHub App for every instance.** Instances couldn't be told apart, and one leaked key would cover every environment.
- **Bot accounts and access tokens, or other VCSs.** Tokens are long-lived and tied to an account rather than to one installation. Other VCSs have no equivalent of a GitHub App, with its own webhook, key and short-lived tokens.
- **`atlantis apply` in every affected environment.** One comment could change dev and prod together.
- **Per-instance commands only (ADR 0012).** Safe, but engineers have to know the instances and repeat commands.
- **Ownership in `atlantis.yaml`.** A pull request could move a prod project to dev, or hide it from prod.
- **Forward every event through one instance's webhook.** The others would then depend on that instance, although GitHub can reach them directly.

## Consequences

- Code planned by one instance never has another environment's credentials, and a pull request can't change which instance owns a directory. Prod's own plans still run pull request code with prod's credentials, after its plan requirements pass.
- A new service in an owned directory is picked up without configuration. A directory in no instance's `owned_dirs` is planned by nobody.
- Engineers learn one command, and one comment still can't apply in several environments.
- One `atlantis plan` can start prod plans. Prod's plan requirements must pass first, so prod needs `approved` among them.
- An instance that is down affects only its own projects, which wait for it: no other instance has its cloud role. High availability comes from replicas of the same instance behind its own domain. If the instance that sorts first is down, refused commands get no reply, and nothing runs.
- GitHub doesn't redeliver failed webhooks by itself. Recovering events missed while an instance was down is separate work, for example by asking GitHub to redeliver them at startup.
- A pull request that also changes a file outside every environment, even a README, needs `-d`, `-p` or `atlantis-<name>` to apply, and isn't automerged.
- Ownership is decided before hooks run, so projects that exist only in an `atlantis.yaml` generated by a pre-workflow hook aren't seen.
- An instance can't see another's module dependency or tool discovery. Modules used by several environments belong outside every `owned_dirs`, where a change to them makes the result uncertain.
- Project names come from the pull request's `atlantis.yaml`, so a pull request can change which instance `-p` reaches. The directory still decides ownership, and the owner's approval requirements still apply.
- Instances need the same map. While a change to `owned_dirs` rolls out, they can disagree about commands without a target, so avoid those until it finishes.
- Results still arrive as one comment and one set of statuses per instance.
- Operators manage one GitHub App per instance. Forwarding adds certificates and network access between instances.
- Bitbucket, GitLab, Gitea and Azure DevOps can't use federation mode.
- It works on every GitHub plan. Enforcing reviews on private repositories needs GitHub Pro for a personal account, or Team or higher for an organization.
- Existing deployments don't change unless they set `instance`.
- Open:
  - API requests must follow the same ownership and approval rules. Until they do, keep the API off on prod. They aren't forwarded.
  - Plan and apply share one set of cloud credentials in each instance.
