#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RUN_ID="${RUN_ID:-$(date -u +%Y%m%dT%H%M%SZ)-$$}"
PG_IMAGE="${PG_IMAGE:-postgres:15-alpine}"
SHARED_IMAGE="${SHARED_IMAGE:-shared-rest:p0-p1-${RUN_ID}}"
NETWORK="shared-rest-p0-p1-${RUN_ID}"
PG_CONTAINER="shared-rest-p0-p1-pg-${RUN_ID}"
SHARED_CONTAINER="shared-rest-p0-p1-app-${RUN_ID}"
RESULT_DIR="${RESULT_DIR:-${ROOT}/tmp/p0-p1-regression-${RUN_ID}}"
REGISTRY_FILE="${RESULT_DIR}/projects.json"
REPORT_JSON="${RESULT_DIR}/report.json"
REPORT_MD="${RESULT_DIR}/RESULTS.md"
APP_PORT="${APP_PORT:-}"

mkdir -p "${RESULT_DIR}"

require_tool() {
  command -v "$1" >/dev/null 2>&1 || {
    echo "$1 is required" >&2
    exit 1
  }
}

free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

capture_app_log() {
  local phase="$1"
  docker logs "${SHARED_CONTAINER}" >"${RESULT_DIR}/${phase}-shared-rest.log" 2>&1 || true
}

cleanup() {
  capture_app_log final
  docker rm -f "${SHARED_CONTAINER}" "${PG_CONTAINER}" >/dev/null 2>&1 || true
  docker network rm "${NETWORK}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

require_tool curl
require_tool docker
require_tool python3

if [[ -z "${APP_PORT}" ]]; then
  APP_PORT="$(free_port)"
fi

docker rm -f "${SHARED_CONTAINER}" "${PG_CONTAINER}" >/dev/null 2>&1 || true
docker network rm "${NETWORK}" >/dev/null 2>&1 || true
docker network create "${NETWORK}" >/dev/null

docker build -t "${SHARED_IMAGE}" "${ROOT}" >"${RESULT_DIR}/docker-build.log" 2>&1
docker run -d --name "${PG_CONTAINER}" --network "${NETWORK}" --network-alias pg \
  -e POSTGRES_PASSWORD=postgres \
  "${PG_IMAGE}" >"${RESULT_DIR}/postgres.cid"

for _ in $(seq 1 120); do
  if docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null 2>&1; then
    break
  fi
  sleep 0.25
done
docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null

docker exec -i "${PG_CONTAINER}" psql -v ON_ERROR_STOP=1 -U postgres -d postgres >/dev/null <<'SQL'
do $$ begin
  if not exists (select 1 from pg_roles where rolname = 'anon') then
    create role anon nologin;
  end if;
end $$;
SQL

for ref in tenant1 tenant2 tenant3 tenant4 tenant5; do
  docker exec "${PG_CONTAINER}" createdb -U postgres "tenant_${ref}"
  docker exec -i "${PG_CONTAINER}" psql -v ON_ERROR_STOP=1 -U postgres -d "tenant_${ref}" >/dev/null <<SQL
create table public.items(id integer primary key, name text not null);
insert into public.items values (1, '${ref}');
create function public.slow(delay_seconds double precision)
returns integer language plpgsql stable as \$\$
begin
  perform pg_sleep(delay_seconds);
  return 1;
end
\$\$;
comment on schema public is 'standard public schema';
grant usage on schema public to anon;
grant select on public.items to anon;
grant execute on function public.slow(double precision) to anon;
SQL
done

cat >"${REGISTRY_FILE}" <<'JSON'
{
  "projects": [
    {"ref":"tenant1","dsn":"postgres://postgres:postgres@pg:5432/tenant_tenant1?sslmode=disable","schemas":["public"],"status":"active"},
    {"ref":"tenant2","dsn":"postgres://postgres:postgres@pg:5432/tenant_tenant2?sslmode=disable","schemas":["public"],"status":"active"},
    {"ref":"tenant3","dsn":"postgres://postgres:postgres@pg:5432/tenant_tenant3?sslmode=disable","schemas":["public"],"status":"active"},
    {"ref":"tenant4","dsn":"postgres://postgres:postgres@pg:5432/tenant_tenant4?sslmode=disable","schemas":["public"],"status":"active"},
    {"ref":"tenant5","dsn":"postgres://postgres:postgres@pg:5432/tenant_tenant5?sslmode=disable","schemas":["public"],"status":"active"},
    {"ref":"broken","dsn":"postgres://postgres:postgres@pg:5432/database_does_not_exist?sslmode=disable","schemas":["public"],"status":"active"},
    {"ref":"paused","dsn":"postgres://postgres:postgres@pg:5432/tenant_tenant1?sslmode=disable","schemas":["public"],"status":"suspended"}
  ]
}
JSON

start_shared() {
  local max_conns="$1"
  local max_waiters="$2"
  local acquire_timeout="$3"
  docker rm -f "${SHARED_CONTAINER}" >/dev/null 2>&1 || true
  docker run -d --name "${SHARED_CONTAINER}" --network "${NETWORK}" \
    -p "127.0.0.1:${APP_PORT}:3000" \
    -v "${REGISTRY_FILE}:/etc/shared-rest/projects.json:ro" \
    -e LISTEN_ADDR=:3000 \
    -e AUTH_REQUIRED=false \
    -e PROJECT_REGISTRY_FILE=/etc/shared-rest/projects.json \
    -e DB_HOST=pg \
    -e DB_USER=postgres \
    -e DB_PASSWORD=postgres \
    -e DB_SSLMODE=disable \
    -e DB_ANON_ROLE=anon \
    -e ALLOWED_DB_ROLES=anon \
    -e DB_SCHEMAS=public \
    -e TENANT_GUARD_SQL= \
    -e TENANT_POOL_MAX_ENTRIES=2 \
    -e TENANT_POOL_MAX_CONNS="${max_conns}" \
    -e TENANT_POOL_MAX_WAITERS="${max_waiters}" \
    -e TENANT_POOL_ACQUIRE_TIMEOUT="${acquire_timeout}" \
    -e READ_RETRY_ATTEMPTS=1 \
    -e READ_RETRY_BACKOFF=25ms \
    -e READ_RETRY_JITTER=0s \
    -e READ_RETRY_BUDGET_PER_SECOND=10 \
    -e READ_RETRY_CIRCUIT_FAILURES=3 \
    -e READ_RETRY_CIRCUIT_OPEN=1s \
    "${SHARED_IMAGE}" >/dev/null
  for _ in $(seq 1 120); do
    if curl -fsS "http://127.0.0.1:${APP_PORT}/health" >/dev/null 2>&1; then
      return
    fi
    sleep 0.25
  done
  docker logs "${SHARED_CONTAINER}" >&2 || true
  return 1
}

start_shared 2 64 5s
BASE_URL="http://127.0.0.1:${APP_PORT}" REPORT_JSON="${RESULT_DIR}/phase1.json" python3 - <<'PY'
import concurrent.futures
import json
import os
import re
import time
import urllib.error
import urllib.request

base = os.environ["BASE_URL"]

def request(path, headers=None, timeout=10):
    started = time.monotonic()
    req = urllib.request.Request(base + path, headers=headers or {})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as response:
            body = response.read().decode()
            return response.status, dict(response.headers.items()), body, time.monotonic() - started
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers.items()), exc.read().decode(), time.monotonic() - started

status, _, body, elapsed = request("/p/unknown/rest/v1/items?select=id")
unknown = json.loads(body)
assert status == 404 and unknown["code"] == "PGRST_GO_PROJECT_NOT_FOUND", (status, body)
assert elapsed < 1.0, elapsed

status, _, body, _ = request("/p/paused/rest/v1/items?select=id")
inactive = json.loads(body)
assert status == 403 and inactive["code"] == "PGRST_GO_PROJECT_INACTIVE", (status, body)

status, _, metrics_before, _ = request("/metrics")
assert status == 200 and "shared_rest_tenant_pools 0" in metrics_before, metrics_before

status, _, body, _ = request("/p/broken/rest/v1/items?select=id")
assert status == 400, (status, body)
status, _, metrics_after_broken, _ = request("/metrics")
assert re.search(r"shared_rest_db_read_retries_total 0(?:\n|$)", metrics_after_broken), metrics_after_broken

refs = ["tenant1", "tenant2", "tenant3", "tenant4", "tenant5"]
def read_one(index):
    ref = refs[index % len(refs)]
    status, _, body, _ = request(f"/p/{ref}/rest/v1/items?select=id,name")
    parsed = json.loads(body)
    return status, parsed, ref

failures = []
with concurrent.futures.ThreadPoolExecutor(max_workers=32) as pool:
    for status, parsed, ref in pool.map(read_one, range(2000)):
        if status != 200 or parsed != [{"id": 1, "name": ref}]:
            failures.append({"status": status, "body": parsed, "ref": ref})
assert not failures, failures[:10]

status, _, metrics_after_churn, _ = request("/metrics")
assert status == 200
pool_match = re.search(r"shared_rest_tenant_pools (\d+)", metrics_after_churn)
assert pool_match and int(pool_match.group(1)) <= 2, metrics_after_churn
assert "closed pool" not in json.dumps(failures).lower()

status, _, body, _ = request("/p/tenant1/rest/v1/", {"Accept": "application/openapi+json"})
spec = json.loads(body)
assert status == 200
assert spec["host"] == "0.0.0.0:3000", spec["host"]
assert spec["info"]["description"] == "", spec["info"]
assert spec["externalDocs"]["url"].endswith("/en/latest/references/api.html")
assert "enum" not in spec["parameters"]["preferParams"]

report = {
    "status": "pass",
    "unknown_ref": {"status": 404, "elapsed_seconds": round(elapsed, 6)},
    "inactive_ref": {"status": 403},
    "non_transient_retry_count": 0,
    "tenant_churn": {"requests": 2000, "concurrency": 32, "failures": 0},
    "cached_pools_after_churn": int(pool_match.group(1)),
    "openapi_metadata": "pass",
}
with open(os.environ["REPORT_JSON"], "w", encoding="utf-8") as out:
    json.dump(report, out, indent=2, sort_keys=True)
    out.write("\n")
PY

capture_app_log phase1
docker rm -f "${SHARED_CONTAINER}" >/dev/null
start_shared 1 1 2s
BASE_URL="http://127.0.0.1:${APP_PORT}" REPORT_JSON="${RESULT_DIR}/phase2.json" python3 - <<'PY'
import concurrent.futures
import json
import os
import time
import urllib.error
import urllib.request

base = os.environ["BASE_URL"]

def request(path, timeout=10):
    req = urllib.request.Request(base + path)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as response:
            return response.status, dict(response.headers.items()), response.read().decode()
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers.items()), exc.read().decode()

status, _, _ = request("/p/tenant1/rest/v1/items?select=id")
assert status == 200

with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
    running = [pool.submit(request, "/p/tenant1/rest/v1/rpc/slow?delay_seconds=0.6") for _ in range(2)]
    time.sleep(0.1)
    started = time.monotonic()
    status, headers, body = request("/p/tenant1/rest/v1/rpc/slow?delay_seconds=0.6")
    elapsed = time.monotonic() - started
    results = [future.result() for future in running]

parsed = json.loads(body)
assert status == 503 and parsed["code"] == "PGRST_GO_POOL_QUEUE_FULL", (status, body)
assert headers.get("Retry-After") == "1", headers
assert elapsed < 0.5, elapsed
assert [item[0] for item in results] == [200, 200], results

status, _, metrics = request("/metrics")
assert status == 200 and "shared_rest_db_overload_rejections_total 1" in metrics, metrics
report = {
    "status": "pass",
    "overload": {
        "status": 503,
        "code": parsed["code"],
        "retry_after": headers.get("Retry-After"),
        "elapsed_seconds": round(elapsed, 6),
    },
    "slow_requests": {"completed": 2, "statuses": [item[0] for item in results]},
}
with open(os.environ["REPORT_JSON"], "w", encoding="utf-8") as out:
    json.dump(report, out, indent=2, sort_keys=True)
    out.write("\n")
PY

PHASE1="${RESULT_DIR}/phase1.json" PHASE2="${RESULT_DIR}/phase2.json" REPORT_JSON="${REPORT_JSON}" REPORT_MD="${REPORT_MD}" python3 - <<'PY'
import json
import os
from datetime import datetime, timezone

with open(os.environ["PHASE1"], encoding="utf-8") as src:
    phase1 = json.load(src)
with open(os.environ["PHASE2"], encoding="utf-8") as src:
    phase2 = json.load(src)
report = {
    "status": "pass" if phase1["status"] == phase2["status"] == "pass" else "fail",
    "generated_at": datetime.now(timezone.utc).isoformat(),
    "phase1": phase1,
    "phase2": phase2,
}
with open(os.environ["REPORT_JSON"], "w", encoding="utf-8") as out:
    json.dump(report, out, indent=2, sort_keys=True)
    out.write("\n")
lines = [
    "# shared-rest P0/P1 local Docker regression",
    "",
    f"- Status: `{report['status']}`",
    f"- Unknown project: `{phase1['unknown_ref']['status']}` in `{phase1['unknown_ref']['elapsed_seconds']:.6f}s`",
    f"- Inactive project: `{phase1['inactive_ref']['status']}`",
    f"- Non-transient retries: `{phase1['non_transient_retry_count']}`",
    f"- Tenant churn: `{phase1['tenant_churn']['requests']}` requests at concurrency `{phase1['tenant_churn']['concurrency']}`, `{phase1['tenant_churn']['failures']}` failures",
    f"- Cached pools after churn: `{phase1['cached_pools_after_churn']}` with cap `2`",
    f"- Overload response: `{phase2['overload']['status']}` / `{phase2['overload']['code']}` / Retry-After `{phase2['overload']['retry_after']}`",
    f"- OpenAPI metadata checks: `{phase1['openapi_metadata']}`",
    "",
    f"JSON report: `{os.environ['REPORT_JSON']}`",
]
with open(os.environ["REPORT_MD"], "w", encoding="utf-8") as out:
    out.write("\n".join(lines) + "\n")
PY

capture_app_log phase2
ln -sfn "$(basename "${RESULT_DIR}")" "${ROOT}/tmp/p0-p1-regression.latest"
echo "p0/p1 local Docker regression passed"
echo "report=${REPORT_MD}"
