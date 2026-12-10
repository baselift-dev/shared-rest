#!/usr/bin/env bash
set -euo pipefail

IMAGE="${IMAGE:-shared-rest:local}"
PORT="${PORT:-}"
NAME="${NAME:-shared-rest-prod-check-$$}"
PLATFORM="${PLATFORM:-}"

aggregate_body=""
plan_body=""
openapi_body=""
cleanup() {
  rm -f "${aggregate_body}" "${plan_body}" "${openapi_body}"
  docker rm -f "${NAME}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

docker rm -f "${NAME}" >/dev/null 2>&1 || true
docker_run_args=()
if [[ -n "${PLATFORM}" ]]; then
  docker_run_args+=(--platform "${PLATFORM}")
fi
if [[ -n "${PORT}" ]]; then
  docker_run_args+=(-p "127.0.0.1:${PORT}:3000")
else
  docker_run_args+=(-p "127.0.0.1::3000")
fi

cid="$(docker run -d "${docker_run_args[@]}" --name "${NAME}" \
  -e AUTH_REQUIRED=false \
  -e DB_HOST=127.0.0.1 \
  -e DB_USER=postgres \
  -e DB_PASSWORD=postgres \
  -e DB_SSLMODE=disable \
  -e DB_AGGREGATES_ENABLED=false \
  -e DB_PLAN_ENABLED=false \
  -e OPENAPI_MODE=disabled \
  -e DB_ROOT_SPEC= \
  -e TENANT_GUARD_SQL= \
  "${IMAGE}")"

if [[ -z "${PORT}" ]]; then
  binding="$(docker port "${NAME}" 3000/tcp)"
  PORT="${binding##*:}"
fi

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
aggregate_body=""

plan_body="$(mktemp)"
plan_status="$(curl -sS -o "${plan_body}" -w '%{http_code}' -H "Accept: application/vnd.pgrst.plan" "http://127.0.0.1:${PORT}/p/demo/rest/v1/widgets?select=id")"
[[ "${plan_status}" == "406" ]]
grep -q '"code":"PGRST107"' "${plan_body}"
rm -f "${plan_body}"
plan_body=""

openapi_body="$(mktemp)"
openapi_status="$(curl -sS -o "${openapi_body}" -w '%{http_code}' -H "Accept: application/openapi+json" "http://127.0.0.1:${PORT}/p/demo/rest/v1/")"
[[ "${openapi_status}" == "404" ]]
grep -q '"code":"PGRST126"' "${openapi_body}"
rm -f "${openapi_body}"
openapi_body=""

echo "container smoke passed for ${IMAGE}: ${cid}"
