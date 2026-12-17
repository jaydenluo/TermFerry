#!/usr/bin/env bash
set -euo pipefail

fixture_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_dir=$(cd "$fixture_dir/../../.." && pwd)
fixture_keys=$(mktemp -d)
project="termferry-db-fixture-$$"
export TERMFERRY_FIXTURE_KEYS="$fixture_keys"
compose=(docker compose --project-name "$project" --file "$fixture_dir/compose.yaml")
if [[ ${TERMFERRY_DATABASE_WITH_DORIS:-0} == 1 ]]; then
  export TERMFERRY_DORIS_NETWORK_PREFIX="${TERMFERRY_DORIS_NETWORK_PREFIX:-192.168.238}"
  compose+=(--file "$fixture_dir/doris.compose.yaml")
fi
if [[ ${TERMFERRY_DATABASE_WITH_MARIADB:-0} == 1 ]]; then
  compose+=(--file "$fixture_dir/mariadb.compose.yaml")
fi
if [[ ${TERMFERRY_DATABASE_WITH_SQLSERVER:-0} == 1 ]]; then
  compose+=(--file "$fixture_dir/sqlserver.compose.yaml")
fi
if [[ ${TERMFERRY_DATABASE_WITH_CLICKHOUSE:-0} == 1 ]]; then
  compose+=(--file "$fixture_dir/clickhouse.compose.yaml")
fi
if [[ ${TERMFERRY_DATABASE_WITH_ORACLE:-0} == 1 ]]; then
  compose+=(--file "$fixture_dir/oracle.compose.yaml")
fi
if [[ ${TERMFERRY_DATABASE_WITH_STARROCKS:-0} == 1 ]]; then
  compose+=(--file "$fixture_dir/starrocks.compose.yaml")
fi

cleanup() {
  "${compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1 || true
  rm -rf -- "$fixture_keys"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

ssh-keygen -q -t ed25519 -N '' -f "$fixture_keys/allowed"
ssh-keygen -q -t ed25519 -N '' -f "$fixture_keys/denied"
cat "$fixture_keys/allowed.pub" >"$fixture_keys/authorized_keys"
printf 'no-port-forwarding %s\n' "$(cat "$fixture_keys/denied.pub")" >>"$fixture_keys/authorized_keys"
chmod 644 "$fixture_keys/authorized_keys"

"${compose[@]}" up --build --wait --wait-timeout 120
endpoint=$("${compose[@]}" port ssh 22)
export TERMFERRY_DATABASE_E2E_SSH_HOST="${endpoint%:*}"
export TERMFERRY_DATABASE_E2E_SSH_PORT="${endpoint##*:}"
export TERMFERRY_DATABASE_E2E_SSH_USER=root
export TERMFERRY_DATABASE_E2E_SSH_KEY="$fixture_keys/allowed"
export TERMFERRY_DATABASE_E2E_SSH_DENIED_KEY="$fixture_keys/denied"
export TERMFERRY_DATABASE_E2E_COMPOSE_FILE="$fixture_dir/compose.yaml"
export TERMFERRY_DATABASE_E2E_COMPOSE_PROJECT="$project"
export TERMFERRY_DATABASE_E2E_MYSQL_DOCKER_ID="$("${compose[@]}" ps -q mysql-docker)"
export TERMFERRY_DATABASE_E2E_POSTGRES_DOCKER_ID="$("${compose[@]}" ps -q postgres-docker)"
export TERMFERRY_DATABASE_E2E_POSTGRES18_DOCKER_ID="$("${compose[@]}" ps -q postgres18-docker)"
export TERMFERRY_DATABASE_E2E_MYSQL_TCP_PORT=3306
export TERMFERRY_DATABASE_E2E_POSTGRES_TCP_PORT=5432
export TERMFERRY_DATABASE_E2E_MYSQL_SOCKET=/sockets/mysql/mysqld.sock
export TERMFERRY_DATABASE_E2E_POSTGRES_SOCKET=/sockets/postgres/.s.PGSQL.5432
export TERMFERRY_DATABASE_E2E_MYSQL_PASSWORD=termferry-fixture-only
export TERMFERRY_DATABASE_E2E_POSTGRES_PASSWORD=termferry-fixture-only
if [[ ${TERMFERRY_DATABASE_WITH_DORIS:-0} == 1 ]]; then
  export TERMFERRY_DATABASE_E2E_DORIS_HOST="$TERMFERRY_DORIS_NETWORK_PREFIX.2"
  export TERMFERRY_DATABASE_E2E_DORIS_HTTP_URL="http://$TERMFERRY_DORIS_NETWORK_PREFIX.2:8030"
  export TERMFERRY_DATABASE_E2E_DORIS_BACKEND_URL="http://$TERMFERRY_DORIS_NETWORK_PREFIX.3:8040"
fi
if [[ ${TERMFERRY_DATABASE_WITH_MARIADB:-0} == 1 ]]; then
  export TERMFERRY_DATABASE_E2E_MARIADB_DOCKER_ID="$("${compose[@]}" ps -q mariadb)"
fi
if [[ ${TERMFERRY_DATABASE_WITH_SQLSERVER:-0} == 1 ]]; then
  export TERMFERRY_DATABASE_E2E_SQLSERVER_DOCKER_ID="$("${compose[@]}" ps -q sqlserver)"
fi
if [[ ${TERMFERRY_DATABASE_WITH_CLICKHOUSE:-0} == 1 ]]; then
  export TERMFERRY_DATABASE_E2E_CLICKHOUSE_DOCKER_ID="$("${compose[@]}" ps -q clickhouse)"
fi
if [[ ${TERMFERRY_DATABASE_WITH_ORACLE:-0} == 1 ]]; then
  export TERMFERRY_DATABASE_E2E_ORACLE_DOCKER_ID="$("${compose[@]}" ps -q oracle)"
fi
if [[ ${TERMFERRY_DATABASE_WITH_STARROCKS:-0} == 1 ]]; then
  export TERMFERRY_DATABASE_E2E_STARROCKS_DOCKER_ID="$("${compose[@]}" ps -q starrocks)"
fi

cd "$repo_dir"
if [[ $# -eq 0 ]]; then
  go test -tags=e2e ./internal/e2e -run '^TestDatabase' -v -count=1
else
  "$@"
fi
