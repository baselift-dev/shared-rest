#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/shared-rest"
PG_CONTAINER="${PG_CONTAINER:-shared-rest-load-pg}"
PG_PORT="${PG_PORT:-55433}"
APP_PORT="${APP_PORT:-31280}"
APP_LOG="${ROOT}/tmp/local-load-app.log"
MASTER_SECRET="${MASTER_SECRET:-master}"
PROJECT_REF="${PROJECT_REF:-demo}"
REQUESTS="${REQUESTS:-240}"
CONCURRENCY="${CONCURRENCY:-24}"
P95_MAX_SECONDS="${P95_MAX_SECONDS:-2.0}"
P99_MAX_SECONDS="${P99_MAX_SECONDS:-5.0}"
LOAD_SUMMARY="${LOAD_SUMMARY:-${ROOT}/tmp/local-load-summary.json}"
DB_NAME="tenant_${PROJECT_REF}"

cleanup() {
  if [[ -n "${app_pid:-}" ]]; then
    kill "${app_pid}" >/dev/null 2>&1 || true
  fi
  docker rm -f "${PG_CONTAINER}" >/dev/null 2>&1 || true
  rm -rf "${workdir:-}"
}
trap cleanup EXIT

mkdir -p "${ROOT}/tmp"
workdir="$(mktemp -d)"
docker rm -f "${PG_CONTAINER}" >/dev/null 2>&1 || true
docker run -d --name "${PG_CONTAINER}" \
  -e POSTGRES_PASSWORD=postgres \
  -p "127.0.0.1:${PG_PORT}:5432" \
  postgres:16-alpine >/dev/null

pg_ready=false
for _ in $(seq 1 100); do
  if docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null 2>&1; then
    pg_ready=true
    break
  fi
  sleep 0.2
done
if [[ "${pg_ready}" != "true" ]]; then
  docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null
fi

psql_root=(psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/postgres" -v ON_ERROR_STOP=1 -q)
psql_ready=false
for _ in $(seq 1 50); do
  if "${psql_root[@]}" -c "select 1" >/dev/null 2>&1; then
    psql_ready=true
    break
  fi
  sleep 0.2
done
if [[ "${psql_ready}" != "true" ]]; then
  "${psql_root[@]}" -c "select 1" >/dev/null
fi

"${psql_root[@]}" <<SQL
create database ${DB_NAME};
SQL

psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}" -v ON_ERROR_STOP=1 -q <<'SQL'
create role anon;
create role authenticated;
create role service_role;

create schema auth;
create or replace function auth.tenant_guard() returns void
language plpgsql
as $$
begin
  if current_setting('app.settings.tenant_id', true) is null then
    raise exception 'missing tenant id';
  end if;
end;
$$;

create table projects (
  id integer primary key,
  name text not null
);
create table tasks (
  id integer primary key,
  project_id integer not null references projects(id),
  title text not null,
  metadata jsonb not null default '{}'::jsonb
);

insert into projects values (1, 'core'), (2, 'edge');
insert into tasks
select i, case when i % 2 = 0 then 1 else 2 end, 'task-' || i::text, jsonb_build_object('rank', i, 'status', case when i % 2 = 0 then 'open' else 'closed' end)
from generate_series(1, 200) as i;

grant usage on schema public, auth to anon, authenticated, service_role;
grant select, insert, update, delete on all tables in schema public to anon, authenticated, service_role;
grant execute on all functions in schema public, auth to anon, authenticated, service_role;
SQL

token="$(
python3 - <<PY
import base64, hashlib, hmac, json, time
master = ${MASTER_SECRET@Q}
ref = ${PROJECT_REF@Q}
derived = base64.urlsafe_b64encode(hmac.new(master.encode(), ("supabase-shared-project-jwt:" + ref).encode(), hashlib.sha256).digest()).rstrip(b"=")
header = base64.urlsafe_b64encode(b'{"alg":"HS256","typ":"JWT"}').rstrip(b"=")
payload = base64.urlsafe_b64encode(json.dumps({"role":"authenticated","exp":int(time.time())+3600}, separators=(",",":")).encode()).rstrip(b"=")
unsigned = header + b"." + payload
sig = base64.urlsafe_b64encode(hmac.new(derived, unsigned, hashlib.sha256).digest()).rstrip(b"=")
print((unsigned + b"." + sig).decode())
PY
)"

AUTH_REQUIRED=true \
SHARED_JWT_MASTER_SECRET="${MASTER_SECRET}" \
LISTEN_ADDR="127.0.0.1:${APP_PORT}" \
DB_HOST=127.0.0.1 \
DB_PORT="${PG_PORT}" \
DB_USER=postgres \
DB_PASSWORD=postgres \
DB_SSLMODE=disable \
DB_AGGREGATES_ENABLED=true \
DB_PLAN_ENABLED=true \
OPENAPI_MODE=follow-privileges \
DB_ROOT_SPEC= \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >"${APP_LOG}" 2>&1 &
app_pid=$!

for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${APP_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${APP_PORT}/health" >/dev/null

url="http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,name,tasks(id,title,metadata-%3E%3Estatus)&tasks.metadata-%3E%3Estatus=eq.open&tasks.limit=20&order=id.asc"
timings="${workdir}/timings.txt"
failures="${workdir}/failures.txt"
: >"${timings}"
: >"${failures}"

start_ns="$(date +%s%N)"
request_pids=()
remove_request_pid() {
  local completed="$1"
  local remaining=()
  local pid
  for pid in "${request_pids[@]}"; do
    if [[ "${pid}" != "${completed}" ]]; then
      remaining+=("${pid}")
    fi
  done
  request_pids=("${remaining[@]}")
}

wait_for_one_request() {
  local completed=""
  wait -n -p completed "${request_pids[@]}"
  remove_request_pid "${completed}"
}

for i in $(seq 1 "${REQUESTS}"); do
  (
    curl -fsS -o /dev/null -w '%{time_total}\n' \
      -H "Authorization: Bearer ${token}" \
      "${url}" >>"${timings}" 2>>"${failures}" || echo "request ${i} failed" >>"${failures}"
  ) &
  request_pids+=("$!")
  if [[ "${#request_pids[@]}" -ge "${CONCURRENCY}" ]]; then
    wait_for_one_request
  fi
done
while [[ "${#request_pids[@]}" -gt 0 ]]; do
  wait_for_one_request
done
end_ns="$(date +%s%N)"

if [[ -s "${failures}" ]]; then
  cat "${failures}" >&2
  exit 1
fi

python3 - <<PY
import json
from pathlib import Path
req = int(${REQUESTS@Q})
p95_max = float(${P95_MAX_SECONDS@Q})
p99_max = float(${P99_MAX_SECONDS@Q})
elapsed = (int(${end_ns@Q}) - int(${start_ns@Q})) / 1_000_000_000
times = sorted(float(x) for x in Path(${timings@Q}).read_text().splitlines() if x.strip())
if len(times) != req:
    raise SystemExit(f"expected {req} timings, got {len(times)}")
def percentile(values, pct):
    idx = max(0, min(len(values) - 1, int(len(values) * pct) - 1))
    return values[idx]
p50 = percentile(times, 0.50)
p95 = percentile(times, 0.95)
p99 = percentile(times, 0.99)
max_latency = times[-1] if times else 0
rps = len(times) / elapsed if elapsed > 0 else 0
summary = {
    "requests": len(times),
    "concurrency": int(${CONCURRENCY@Q}),
    "rps": round(rps, 1),
    "p50_seconds": round(p50, 3),
    "p95_seconds": round(p95, 3),
    "p99_seconds": round(p99, 3),
    "max_seconds": round(max_latency, 3),
    "elapsed_seconds": round(elapsed, 2),
    "p95_max_seconds": p95_max,
    "p99_max_seconds": p99_max,
}
Path(${LOAD_SUMMARY@Q}).write_text(json.dumps(summary, sort_keys=True) + "\n")
if p95 > p95_max:
    raise SystemExit(f"p95 {p95:.3f}s exceeds {p95_max:.3f}s")
if p99 > p99_max:
    raise SystemExit(f"p99 {p99:.3f}s exceeds {p99_max:.3f}s")
print(f"local load passed: requests={len(times)} concurrency={${CONCURRENCY@Q}} rps={rps:.1f} p50={p50:.3f}s p95={p95:.3f}s p99={p99:.3f}s max={max_latency:.3f}s elapsed={elapsed:.2f}s")
PY
