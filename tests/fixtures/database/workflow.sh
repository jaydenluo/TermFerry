#!/usr/bin/env bash
set -euo pipefail

fixture_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_dir=$(cd "$fixture_dir/../../.." && pwd)
fixture_keys=$(mktemp -d)
project="termferry-db-workflow-$$"
export TERMFERRY_FIXTURE_KEYS="$fixture_keys"
compose=(docker compose --project-name "$project" --file "$fixture_dir/workflow.compose.yaml")

cleanup() {
  "${compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1 || true
  rm -rf -- "$fixture_keys"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

ssh-keygen -q -t ed25519 -N '' -f "$fixture_keys/allowed"
cp "$fixture_keys/allowed.pub" "$fixture_keys/authorized_keys"
chmod 644 "$fixture_keys/authorized_keys"
"${compose[@]}" up --build --wait --wait-timeout 90
export TERMFERRY_DATABASE_WORKFLOW_SOURCE_PORT=$("${compose[@]}" port source-ssh 22 | cut -d: -f2)
export TERMFERRY_DATABASE_WORKFLOW_TARGET_PORT=$("${compose[@]}" port target-ssh 22 | cut -d: -f2)
export TERMFERRY_DATABASE_WORKFLOW_SOURCE_DB=$("${compose[@]}" ps -q source-postgres)
export TERMFERRY_DATABASE_WORKFLOW_TARGET_IP=$("${compose[@]}" exec -T target-ssh hostname -I | tr -d '[:space:]')
export TERMFERRY_DATABASE_WORKFLOW_SOURCE_IP=$("${compose[@]}" exec -T source-ssh hostname -I | tr -d '[:space:]')
export TERMFERRY_DATABASE_WORKFLOW_SSH_KEY="$fixture_keys/allowed"
"${compose[@]}" exec -T source-ssh ip route replace prohibit "$TERMFERRY_DATABASE_WORKFLOW_TARGET_IP/32"
"${compose[@]}" exec -T target-ssh ip route replace prohibit "$TERMFERRY_DATABASE_WORKFLOW_SOURCE_IP/32"
if [[ ${TERMFERRY_DATABASE_WORKFLOW_LARGE:-0} == 1 ]]; then
  "${compose[@]}" exec -T source-ssh tc qdisc replace dev eth0 root netem delay 30ms
  "${compose[@]}" exec -T target-ssh tc qdisc replace dev eth0 root netem delay 30ms
fi

cd "$repo_dir"
go test -tags=e2e ./internal/e2e -run '^TestDatabaseCrossHostWorkflow$' -count=1 -v "$@"
