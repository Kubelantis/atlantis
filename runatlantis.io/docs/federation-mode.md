# Federation Mode

In federation mode, several Atlantis servers, called instances, serve one GitHub
repository. Each has its own cloud credentials and acts only on the directories it
owns. To engineers they behave like one Atlantis: `atlantis plan` plans everything the
pull request changes, with each instance planning its part.

Use it when one repository manages several accounts, regions or clouds, and no single
server should hold credentials for all of them. If one server's credentials are fine for
the whole repository, you don't need it.

::: warning
Federation mode is new and hasn't been used in production yet. Try it on a test
repository first. It needs Atlantis v0.45.0 or later.
:::

## Requirements

- GitHub. Other VCS hosts aren't supported.
- Kubernetes, and one Helm release in its own namespace for each instance.
- A GitHub account of its own for each instance: a
  [GitHub App](access-credentials.md#github-app), or a machine user with a
  [token](access-credentials.md#github-user). Use an app in production. Its tokens
  expire after an hour, it reaches only the repositories it's installed on, and it comes
  with its own webhook. Tokens have [limits](#with-a-token) that apps don't.
- A URL for each instance that GitHub can reach.

These flags can't be used: `--api-secret`, `--enable-drift-detection`,
`--silence-vcs-status-no-plans` and `--silence-vcs-status-no-projects`. The
installation map replaces `--automerge`, `--automerge-method` and
`--disable-automerge-label`.

## Set It Up

### 1. Write the installation map

The installation map says which instance owns which directories. Every instance gets the
same file:

```yaml
# installation.yaml
shared_command: atlantis
default_instance: default
automerge:
  enabled: true
instances:
  aws-prod:
    owned_dirs: ['^aws/111111111111/']
    bot: acme-atlantis-aws-prod
  gcp:
    owned_dirs: ['^gcp/']
    bot: acme-atlantis-gcp
  default:
    bot: acme-atlantis-default
```

| Key | Meaning |
| --- | --- |
| `default_instance` | Required. Owns every directory that no other instance owns. |
| `shared_command` | Optional. The command every instance answers to. If you're replacing an existing Atlantis, leave it out until [step 6](#_6-turn-on-the-shared-command). |
| `automerge` | Optional, off by default. Whether pull requests are merged once every instance is done, for all instances alike. `enabled: true` turns it on, `method` is `merge`, `rebase` or `squash`, and `disable_label` names a pull request label that prevents it. |
| `owned_dirs` | Regular expressions that start with `^`. They're matched against a project's directory with a trailing slash, so `^gcp/` covers `gcp` and `gcp/network`. Instances can't own the same directory. |
| `bot` | The slug of the instance's GitHub App, which GitHub makes from the app's name. App names are unique across GitHub and at most 34 characters long, so start them with your organization's name. |
| `user` | The GitHub username of an instance that uses a token. Every instance has either `bot` or `user`, and no two instances can share an account. |
| `executable_name` | Optional. The instance's own command, by default `atlantis-<name>`. |
| `vcs_status_name` | Optional. The name its commit statuses start with, by default `atlantis-<name>`. |

Check the file, also in the CI of the repository you keep it in:

```bash
atlantis validate-instances installation.yaml
```

Whoever can change this file decides which credentials plan a directory, so require a
review for it. Instances only use the deployed copy, never the one in a pull request.

### 2. Give each instance a GitHub account

#### With a GitHub App

If you already have an app for an instance, put its credentials in the Secret as shown in
the last command below, and skip the rest of this step. Otherwise, the instance can
create one. Start it with its `bot` as a placeholder user:

```bash
kubectl create namespace atlantis-aws-prod
kubectl -n atlantis-aws-prod create secret generic atlantis-vcs \
  --from-literal=ATLANTIS_GH_USER=acme-atlantis-aws-prod \
  --from-literal=ATLANTIS_GH_TOKEN=placeholder \
  --from-literal=ATLANTIS_GH_ORG=acme \
  --from-literal=ATLANTIS_WEB_BASIC_AUTH=true \
  --from-literal=ATLANTIS_WEB_USERNAME=admin \
  --from-literal=ATLANTIS_WEB_PASSWORD=...
```

Install it as described in [step 3](#_3-install-each-instance). Until it has an app it
ignores all events. Then:

1. Open `https://<instance URL>/github-app/setup` and select **Setup**. Keep the proposed
   name. If it's taken, choose another and change `bot` in the map to the new app's slug.
1. Install the app on the repository, using the link on the page you return to.
1. Replace the placeholder with the credentials on that page, and restart:

    ```bash
    kubectl -n atlantis-aws-prod delete secret atlantis-vcs
    kubectl -n atlantis-aws-prod create secret generic atlantis-vcs \
      --from-literal=ATLANTIS_GH_APP_ID=... \
      --from-file=ATLANTIS_GH_APP_KEY=aws-prod-app-key.pem \
      --from-literal=ATLANTIS_GH_WEBHOOK_SECRET=... \
      --from-literal=ATLANTIS_WEB_BASIC_AUTH=true \
      --from-literal=ATLANTIS_WEB_USERNAME=admin \
      --from-literal=ATLANTIS_WEB_PASSWORD=...
    kubectl -n atlantis-aws-prod rollout restart statefulset/atlantis
    ```

The app comes with a webhook to its instance, so don't add webhooks to the repository.
An instance refuses to start if its key belongs to another app than its `bot`.

#### With a token

GitHub has two types of token, and neither does everything an app does:

| | Fine-grained token | Classic token |
| --- | --- | --- |
| Reaches | Only the repositories you select | Every repository the user can access |
| `Contents` can be read-only | Yes | No |
| User who is an outside collaborator | Doesn't work | Works |
| `--gh-allow-mergeable-bypass-apply` | May not work | Only with [rulesets](#block-merging-before-apply) |

1. Create a machine user for the instance, and give it write access to the repository.
   For a fine-grained token, make it a member of the organization.
1. Set `user` to its username in the map, instead of `bot`.
1. Create a [token](access-credentials.md#github-user) for it. Give a classic token the
   `repo` scope, and the user access to this repository only. Limit a fine-grained token
   to this repository. It needs `Contents: read and write` for automerge; without
   automerge, keep `Contents` read-only.
1. Put the token in the Secret, with a password for the instance's web pages, which are
   otherwise open to anyone who can reach its URL:

    ```bash
    kubectl create namespace atlantis-aws-prod
    kubectl -n atlantis-aws-prod create secret generic atlantis-vcs \
      --from-literal=ATLANTIS_GH_USER=acme-atlantis-aws-prod \
      --from-literal=ATLANTIS_GH_TOKEN=... \
      --from-literal=ATLANTIS_GH_WEBHOOK_SECRET=... \
      --from-literal=ATLANTIS_WEB_BASIC_AUTH=true \
      --from-literal=ATLANTIS_WEB_USERNAME=admin \
      --from-literal=ATLANTIS_WEB_PASSWORD=...
    ```

1. Add a [webhook](configuring-webhooks.md) to the repository for this instance, with its
   own URL and secret.

An instance refuses to start if its token belongs to another user than its `user`. Don't
use a person's account: Atlantis ignores commands from the accounts of all instances.

### 3. Install each instance

Each instance has its own values file:

```yaml
# aws-prod.yaml
federation:
  instance: aws-prod
vcsSecretName: atlantis-vcs
atlantisUrl: https://atlantis-aws-prod.example.com
repoAllowlist: github.com/acme/infra
serviceAccount:
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::111111111111:role/atlantis
repoConfig: |
  repos:
    - id: github.com/acme/infra
      plan_requirements: [approved]
      apply_requirements: [approved, mergeable]
  metrics:
    prometheus:
      endpoint: /metrics
externalStores:
  planStore:
    enabled: true
    bucket: acme-atlantis
    region: eu-west-1
```

Pass the map as a file, so that all instances use the same one:

```bash
helm upgrade --install atlantis deploy/helm/atlantis -n atlantis-aws-prod -f aws-prod.yaml \
  --set-file federation.installationMap=installation.yaml
```

The chart refuses to render most invalid maps. It can't detect `owned_dirs` that overlap;
`validate-instances` does, and so does the server, which then doesn't start.

::: danger
Never install two instances in one namespace, or give them the same plan or log store
location. They would release each other's locks and delete each other's plans.
:::

Instances can share a bucket. By default each keeps its plans under
`atlantis/<instance>/plans` and its job logs under `atlantis/<instance>/job-logs`. If you
set `prefix` yourself, make it different for every instance. A prefix keeps instances
apart but isn't a permission: limit each instance's cloud role to its own prefix, because
plans can contain secrets.

Give each instance credentials for its own directories only. The default instance plans
any directory that isn't in the map, including new ones a pull request adds, so give it
the least privileged credentials and `plan_requirements: [approved]`.

### 4. Set the repository's rules on GitHub

Every instance reports its statuses on every pull request. One that owns nothing in it
reports success. You can therefore require these checks for each instance, and pin each
to the instance's app if it has one:

- `atlantis-<name>/plan`
- `atlantis-<name>/policy_check`

Leave `atlantis-<name>/apply` optional. Automerge waits for every instance's apply either
way.

A plan runs code from the pull request with the instance's cloud credentials. With
`plan_requirements: [approved]`, as in the example, nothing is planned until the pull
request is approved and someone then comments `atlantis plan`, or `atlantis-<name> plan`
without a shared command. Until then, the plan check of each instance that owns a
changed directory fails.

Pre-workflow hooks don't wait for the approval: they run in a clone of the pull request
before it's checked. On an instance with sensitive credentials, hooks must not run code
from the pull request.

Atlantis relies on GitHub for who may approve. An instance's account can approve pull
requests, set statuses and, with write access to `Contents`, push commits. To keep one
compromised instance from reaching the others' credentials:

- Require code owner reviews, and don't make an instance's account a code owner. This
  protects applies that require `mergeable`. `approved` alone accepts any approving
  review, also one by an instance.
- Dismiss approvals when new commits arrive. Otherwise code pushed after an approval is
  planned as approved.
- If you don't use automerge, give the instances' accounts read-only access to `Contents`,
  so that they can't push code. Apps created on the setup page have write access; change
  it in the app's settings. A classic token can't be read-only. With automerge the
  accounts need write access, so limit what the cloud credentials used for plans can do.

#### Block merging before apply

With the apply checks optional, someone can still merge by hand before everything is
applied. To have GitHub prevent that, require `atlantis-<name>/apply` for each instance
too. If `mergeable` is an apply requirement, also set
[`--gh-allow-mergeable-bypass-apply`](server-configuration.md#gh-allow-mergeable-bypass-apply)
in every instance. Otherwise the pull request waits for the apply, and the apply for the
pull request.

With that flag, Atlantis works out itself which required checks are missing, so its
account must be able to read them:

- A GitHub App needs the `Administration: read` permission, which apps created on the
  setup page have.
- With a classic token, require the checks in a ruleset. GitHub hides classic branch
  protection rules from users who aren't admins, and Atlantis would then apply although a
  required check failed.
- Don't use a fine-grained token. GitHub
  [doesn't support](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/creating-a-personal-access-token#fine-grained-personal-access-tokens-limitations)
  its Checks API with them, so applies may be refused.

### 5. Try it

Open a pull request that changes a directory of two instances. With
`plan_requirements: [approved]`, their plan checks fail at first. Approve the pull request
and comment `atlantis-<name> plan` for each of them. Then check that:

- each instance plans its own directory, and the others report success
- `atlantis-gcp plan` is answered by one instance only
- `atlantis-gcp plan -d <directory of another instance>` is refused
- the pull request is merged after the last apply, if automerge is on in the map

### 6. Turn on the shared command

A server outside federation mode also answers to `atlantis`, and would run every command
a second time. If you're replacing one:

1. Apply or unlock its open plans.
1. Stop it, and remove its webhook and its required checks from the repository.
1. Add `shared_command: atlantis` to the map and upgrade every instance.
1. Comment `atlantis plan` on the pull requests that are still open.

While both run, they don't share locks. Don't plan the same directory with both.

## Commands

| Comment | What happens |
| --- | --- |
| `atlantis plan` or `atlantis apply` | Each instance acts on its own projects |
| `atlantis plan -d <dir>` or `-p <project>` | The instance that owns it acts |
| `atlantis unlock`, `approve_policies`, `cancel` | Each instance acts on its own locks and plans |
| `atlantis import` or `state rm` with `-d <dir>` or `-p <project>` | The instance that owns it acts. Without a directory or project it's refused, and patterns aren't accepted, so that only one instance changes its state |
| `atlantis-<name> <command>` or `@<bot or user> <command>` | Only that instance acts |

An instance with nothing to do doesn't comment. Instances apply at the same time and in
no particular order. Projects that must be applied in order belong to the same instance.

## Change the Map

Every instance needs the same map, so upgrade all of them after a change. To move a
directory to another instance:

1. Apply or `unlock` the plans for the directory.
1. Change the map and upgrade every instance. Don't plan or apply the directory until
   [all of them have the new map](#check-that-every-instance-has-the-same-map), because
   two instances could own it in between.
1. Comment `atlantis plan -d <dir>` on the pull requests that change it.

To add an instance, first create its account and install it, then upgrade the others. Until
it's running, its directories aren't planned and automerge waits for its statuses. To
remove one, take it out of the map, upgrade the others, and then uninstall it. Also
remove its required checks from the repository.

### Check that every instance has the same map

Instances don't compare their maps, so one that missed an upgrade keeps running with the
old one. Two instances could then own the same directory, or none. To find that, each
instance publishes a SHA-256 hash of its map:

- as the metric `atlantis_federation_installation_map_info`, which is always 1 and has
  the labels `sha256` and `federation_instance`, where `aws-prod` is written `aws_prod`
- as `installation_map` in the responses of `/healthz`, `/readyz` and `/status`
- in its log when it starts

`atlantis validate-instances installation.yaml` prints the hash that a map will have. It
covers what the map means, not the file: comments, formatting, order and defaults that are
written out don't change it.

If one Prometheus scrapes all instances, this alert reports maps that still differ after
an upgrade should be finished:

```yaml
- alert: AtlantisInstallationMapsDiffer
  expr: count(count by (sha256) (atlantis_federation_installation_map_info)) > 1
  for: 15m
```

If it also scrapes instances that serve other repositories with another map, limit the
expression to those that belong together, for example by `namespace`. Instances that aren't
running or aren't scraped don't show up.

## Automerge

One policy, `automerge` in the installation map, applies to all instances. Whichever
instance applies last does the merge, so it can't differ between them:

- An instance refuses to start with `--automerge`, `--automerge-method` or
  `--disable-automerge-label`.
- `automerge` in `atlantis.yaml` is ignored, because a pull request can change that file.
- `--auto-merge-disabled` and `--auto-merge-method` still work for a single
  `atlantis apply`.

If automerge is on and a plan fails, that instance discards its other plans for the pull
request, [as a single Atlantis does](automerging.md#all-plans-must-succeed). Plans of
other instances stay, but nothing is merged until all of them have succeeded.

An instance never sets a successful plan status while an earlier apply or policy check
status might be out of date. If GitHub rejects a status update, the instance doesn't
start the plan, or reports it as failed, and says so in a comment. Run `plan` again once
GitHub accepts updates.

The same goes for commands that can make a successful apply status wrong. `apply`,
`import`, `state rm`, `unlock` and discarding a plan in the web UI first set the apply
status to pending. If GitHub rejects that, nothing is changed and the reply says so.
After an `import` or `state rm`, the status stays pending until the project is planned
again, also if the project was already applied or the command failed half way.
`apply`, `import` and `state rm` also stop if another instance has already merged the
pull request.

An instance reads all statuses right before it merges, but a command that starts in the
same moment can still be missed. To close that gap, have GitHub
[require the apply checks](#block-merging-before-apply), so that it refuses the merge
itself.

## Troubleshooting

| Problem | Cause |
| --- | --- |
| The server stops with `the GitHub App key belongs to …` | The key is of another app, or `bot` isn't the app's slug. The slug is at the end of the app's URL, `github.com/apps/<slug>`. |
| The server stops with `the GitHub token belongs to …` | The token is of another user than `user` in the map. |
| The server stops with `… so it needs a GitHub App` | The instance has a `bot` in the map, but `ATLANTIS_GH_USER` is still set next to the app's credentials, or isn't the `bot`. For a token, set `user` in the map instead. |
| `atlantis plan` gets no reply | `shared_command` isn't set, or nothing in the pull request needs planning. The commit statuses say what each instance did. |
| `instance not found` | No project in `atlantis.yaml` has the name given with `-p`. |
| A pull request isn't merged automatically | A status of some instance is missing or not successful, or an account other than the instance's set it. |
| The plan check fails with `Pull request must be approved` | `plan_requirements: [approved]` is set. Approve the pull request, then comment `atlantis-<name> plan`, or `atlantis plan` for all instances. |
| A check of one instance never appears | That instance was down when the pull request changed, its app isn't installed on the repository, or its webhook is missing. Comment `atlantis-<name> plan` once it's up. |
