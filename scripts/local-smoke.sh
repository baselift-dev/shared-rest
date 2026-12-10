#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/shared-rest"
PORT="${PORT:-31080}"
LOG="${ROOT}/tmp/local-smoke.log"

mkdir -p "${ROOT}/tmp"

AUTH_REQUIRED=false \
LISTEN_ADDR="127.0.0.1:${PORT}" \
DB_HOST=127.0.0.1 \
DB_USER=postgres \
DB_PASSWORD=postgres \
DB_SSLMODE=disable \
DB_AGGREGATES_ENABLED=false \
DB_PLAN_ENABLED=false \
OPENAPI_MODE=disabled \
DB_ROOT_SPEC= \
TENANT_GUARD_SQL= \
"${BIN}" >"${LOG}" 2>&1 &
pid=$!
trap 'kill "${pid}" >/dev/null 2>&1 || true' EXIT

for _ in $(seq 1 50); do
  if curl -fsS "http://127.0.0.1:${PORT}/health" >/dev/null; then
    break
  fi
  sleep 0.1
done

curl -fsS "http://127.0.0.1:${PORT}/health" | grep -q '^ok'
curl -fsS "http://127.0.0.1:${PORT}/ready" | grep -q '^ok'
curl -fsS "http://127.0.0.1:${PORT}/live" | grep -q '^ok'
curl -fsS "http://127.0.0.1:${PORT}/metrics" | grep -q '^shared_rest_tenant_pools'
aggregate_body="$(mktemp)"
aggregate_status="$(curl -sS -o "${aggregate_body}" -w '%{http_code}' "http://127.0.0.1:${PORT}/p/demo/rest/v1/widgets?select=id.count()")"
[[ "${aggregate_status}" == "400" ]]
grep -q '"code":"PGRST123"' "${aggregate_body}"
rm -f "${aggregate_body}"
plan_body="$(mktemp)"
plan_status="$(curl -sS -o "${plan_body}" -w '%{http_code}' -H "Accept: application/vnd.pgrst.plan" "http://127.0.0.1:${PORT}/p/demo/rest/v1/widgets?select=id")"
[[ "${plan_status}" == "406" ]]
grep -q '"code":"PGRST107"' "${plan_body}"
rm -f "${plan_body}"
openapi_body="$(mktemp)"
openapi_status="$(curl -sS -o "${openapi_body}" -w '%{http_code}' -H "Accept: application/openapi+json" "http://127.0.0.1:${PORT}/p/demo/rest/v1/")"
[[ "${openapi_status}" == "404" ]]
grep -q '"code":"PGRST126"' "${openapi_body}"
rm -f "${openapi_body}"

echo "local smoke passed on http://127.0.0.1:${PORT}"
