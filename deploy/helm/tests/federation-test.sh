#!/usr/bin/env bash
# Checks how the chart renders federation mode, and that it rejects invalid
# installation maps. Run from anywhere: deploy/helm/tests/federation-test.sh
set -euo pipefail

cd "$(dirname "$0")"
chart=../atlantis
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
failures=0

render() {
  local map=$1
  shift
  helm template atlantis "$chart" --set vcsSecretName=atlantis-vcs \
    --set federation.instance=gcp --set-file "federation.installationMap=$map" "$@"
}

fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

# has DESCRIPTION TEXT FILE
has() {
  grep -qF -- "$2" "$3" || fail "$1: expected $2"
}

render installation.yaml > "$tmp/on.yaml"
has "instance" 'instance: "gcp"' "$tmp/on.yaml"
has "map" 'default_instance: default' "$tmp/on.yaml"
has "map path" 'value: /etc/atlantis/installation.yaml' "$tmp/on.yaml"
has "git credentials" 'name: ATLANTIS_WRITE_GIT_CREDS' "$tmp/on.yaml"

# The pods must restart when only the map changes.
sed 's/111111111111/333333333333/' installation.yaml > "$tmp/changed.yaml"
render "$tmp/changed.yaml" > "$tmp/on2.yaml"
if [ "$(grep checksum/config "$tmp/on.yaml")" = "$(grep checksum/config "$tmp/on2.yaml")" ]; then
  fail "a changed map must change the pod template"
fi

helm template atlantis "$chart" --set vcsSecretName=atlantis-vcs > "$tmp/off.yaml"
if grep -qE 'installation.yaml|ATLANTIS_INSTANCE_CONFIG|ATLANTIS_WRITE_GIT_CREDS|instance: "' "$tmp/off.yaml"; then
  fail "federation mode must be off by default"
fi

# Instances that share a bucket must not share plans or logs by default.
stores=(--set externalStores.planStore.enabled=true --set externalStores.planStore.bucket=b --set externalStores.planStore.region=r
  --set externalStores.logStore.enabled=true --set externalStores.logStore.bucket=b --set externalStores.logStore.region=r)
render installation.yaml "${stores[@]}" > "$tmp/stores.yaml"
has "plan prefix" 'prefix: "atlantis/gcp/plans"' "$tmp/stores.yaml"
has "log prefix" 'prefix: "atlantis/gcp/job-logs"' "$tmp/stores.yaml"
render installation.yaml "${stores[@]}" --set externalStores.planStore.prefix=custom > "$tmp/stores.yaml"
has "own plan prefix" 'prefix: "custom"' "$tmp/stores.yaml"
helm template atlantis "$chart" --set vcsSecretName=atlantis-vcs "${stores[@]}" > "$tmp/stores.yaml"
has "plan prefix without federation mode" 'prefix: "atlantis/plans"' "$tmp/stores.yaml"
has "log prefix without federation mode" 'prefix: "atlantis/job-logs"' "$tmp/stores.yaml"

# rejects EXPECTED_ERROR MAP [HELM_ARGS...]
rejects() {
  local expected=$1 map=$2
  shift 2
  if render "$map" "$@" > /dev/null 2> "$tmp/err"; then
    fail "must be rejected with: $expected"
  elif ! grep -qF -- "$expected" "$tmp/err"; then
    fail "expected \"$expected\", got: $(cat "$tmp/err")"
  fi
}

# rejects_edit EXPECTED_ERROR SED_EXPRESSION
rejects_edit() {
  sed -E "$2" installation.yaml > "$tmp/map.yaml"
  if cmp -s installation.yaml "$tmp/map.yaml"; then
    fail "\"$2\" changes nothing"
  fi
  rejects "$1" "$tmp/map.yaml"
}

rejects_edit 'default_instance is required' '/^default_instance/d'
rejects_edit 'default_instance "nope" is not in instances' 's/^default_instance.*/default_instance: nope/'
rejects_edit 'federation.instance "gcp" is not in instances, which has aws-dev, aws-prod, default' '/^  gcp:/d'
rejects_edit 'unknown key "shared_comand"' 's/^shared_command/shared_comand/'
rejects_edit 'automerge must have the keys' 's/^automerge.*/automerge: true/'
rejects_edit 'automerge: unknown key "methd"' 's/method: squash/methd: squash/'
rejects_edit 'automerge: method "fast" must be one of' 's/method: squash/method: fast/'
rejects_edit 'method and disable_label need enabled: true' 's/enabled: true, //'
rejects_edit 'unknown key "dirs"' 's/^(  aws-prod: \{ )owned_dirs/\1dirs/'
rejects_edit 'instance "aws-prod": owned_dirs is required' "s/owned_dirs: \['\^aws[^]]*\], //"
rejects_edit 'instance "default": bot is required' 's/bot: acme-atlantis-default/bot: ""/'
rejects_edit 'is not a GitHub App slug' 's/acme-atlantis-default/acme_default/'
rejects_edit 'have the same bot or user "acme-atlantis-gcp"' 's/acme-atlantis-default/acme-atlantis-gcp/'
rejects_edit 'have the same bot or user "acme-atlantis-gcp"' 's/user: Acme-Atlantis-Dev/user: Acme-Atlantis-GCP/'
rejects_edit "bot and user can't both be set" 's/user: Acme-Atlantis-Dev/user: x, bot: y/'
rejects_edit 'is not a GitHub username' 's/user: Acme-Atlantis-Dev/user: "x[bot]"/'
rejects_edit 'have the same command "atlantis-default"' 's/tf-gcp/atlantis-default/'
rejects_edit 'have the same commit status name "atlantis-default"' 's/TF.gcp/Atlantis-Default/'
rejects_edit 'have the same owned_dirs "^gcp/"' "s#\^aws/111111111111/#^gcp/#"
rejects_edit 'missing closing )' "s#\^gcp/#^(gcp/#"
rejects_edit 'command "atlantis" is the shared_command' 's/tf-gcp/atlantis/'
rejects_edit 'executable_name "run" isn'"'"'t allowed' 's/tf-gcp/run/'
rejects_edit 'shared_command "terraform" isn'"'"'t allowed' 's/^shared_command.*/shared_command: terraform/'
rejects_edit 'vcs_status_name "TF/gcp" isn'"'"'t allowed' 's#TF.gcp#TF/gcp#'
rejects_edit 'name must be lowercase' 's/^  aws-prod/  AWS/'
rejects_edit 'address isn'"'"'t supported yet' 's/tf-gcp,/tf-gcp, address: "https:\/\/gcp.internal",/'
echo '{' > "$tmp/broken.yaml"
rejects 'federation.installationMap: ' "$tmp/broken.yaml"
: > "$tmp/empty.yaml"
rejects 'needs federation.installationMap' "$tmp/empty.yaml"
rejects 'needs federation.instance' installation.yaml --set federation.instance=
rejects 'instead of instance in repoConfig' installation.yaml --set repoConfig='instance: gcp'

if [ "$failures" -gt 0 ]; then
  echo "$failures checks failed" >&2
  exit 1
fi
echo "federation mode checks passed"
