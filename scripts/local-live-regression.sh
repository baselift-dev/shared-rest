#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/shared-rest"

pick_free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

PG_CONTAINER="${PG_CONTAINER:-shared-rest-live-regression-pg-$$}"
PG_PORT="${PG_PORT:-$(pick_free_port)}"
APP_PORT="${APP_PORT:-$(pick_free_port)}"
APP_LOG="${ROOT}/tmp/local-live-regression-app.log"
MASTER_SECRET="${MASTER_SECRET:-master}"
PROJECT_REF="${PROJECT_REF:-demo}"
DB_NAME="tenant_${PROJECT_REF}"
RUN_LIVE_LOAD="${RUN_LIVE_LOAD:-false}"
LIVE_LOAD_SUMMARY="${LIVE_LOAD_SUMMARY:-${ROOT}/tmp/local-live-load-summary.json}"
WAIT_INTERVAL="${WAIT_INTERVAL:-0.2}"
WAIT_PG_READY_ATTEMPTS="${WAIT_PG_READY_ATTEMPTS:-300}"
WAIT_PSQL_ATTEMPTS="${WAIT_PSQL_ATTEMPTS:-150}"
WAIT_APP_ATTEMPTS="${WAIT_APP_ATTEMPTS:-300}"

print_failure_context() {
  local status="$1"
  echo "local live regression failed with status ${status}" >&2
  if docker ps -a --format '{{.Names}}' | grep -qx "${PG_CONTAINER}"; then
    echo "postgres container logs:" >&2
    docker logs --tail 80 "${PG_CONTAINER}" >&2 || true
  fi
  if [[ -f "${APP_LOG}" ]]; then
    echo "shared-rest app log:" >&2
    tail -80 "${APP_LOG}" >&2 || true
  fi
}

cleanup() {
  local status=$?
  trap - EXIT
  if [[ "${status}" -ne 0 ]]; then
    print_failure_context "${status}"
  fi
  if [[ -n "${app_pid:-}" ]]; then
    kill "${app_pid}" >/dev/null 2>&1 || true
  fi
  docker rm -f "${PG_CONTAINER}" >/dev/null 2>&1 || true
  exit "${status}"
}
trap cleanup EXIT

mkdir -p "${ROOT}/tmp"
docker rm -f "${PG_CONTAINER}" >/dev/null 2>&1 || true
docker run -d --name "${PG_CONTAINER}" \
  -e POSTGRES_PASSWORD=postgres \
  -p "127.0.0.1:${PG_PORT}:5432" \
  postgres:16-alpine >/dev/null

for _ in $(seq 1 "${WAIT_PG_READY_ATTEMPTS}"); do
  if docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null 2>&1; then
    break
  fi
  sleep "${WAIT_INTERVAL}"
done
docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null

psql_root=(psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/postgres" -v ON_ERROR_STOP=1 -q)
for _ in $(seq 1 "${WAIT_PSQL_ATTEMPTS}"); do
  if "${psql_root[@]}" -c "select 1" >/dev/null 2>&1; then
    break
  fi
  sleep "${WAIT_INTERVAL}"
done
"${psql_root[@]}" -c "select 1" >/dev/null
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
  details text,
  metadata jsonb not null default '{}'::jsonb
);
create table tags (
  id integer primary key,
  name text not null
);
create table task_tags (
  task_id integer not null references tasks(id),
  tag_id integer not null references tags(id),
  primary key (task_id, tag_id)
);

insert into projects values (1, 'core'), (2, 'empty');
insert into tasks values
  (10, 1, 'design', null, '{"status":"open","rank":1}'::jsonb),
  (11, 1, 'build', 'ship it', '{"status":"closed","rank":2}'::jsonb);
alter table tasks add column search_vector tsvector generated always as (
  to_tsvector('english', title || ' ' || coalesce(details, ''))
) stored;
insert into tags values (100, 'api'), (101, 'go');
insert into task_tags values (10, 100), (10, 101), (11, 101);

create or replace function search_tasks(term text)
returns setof tasks
language sql
stable
as $$
  select * from tasks where title ilike '%' || term || '%' order by id
$$;

create or replace function sayhello(name text)
returns text
language sql
stable
as $$
  select 'Hello, ' || name
$$;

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
DB_MAX_ROWS=0 \
DB_AGGREGATES_ENABLED=true \
DB_PLAN_ENABLED=true \
OPENAPI_MODE=follow-privileges \
DB_ROOT_SPEC= \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >"${APP_LOG}" 2>&1 &
app_pid=$!

for _ in $(seq 1 "${WAIT_APP_ATTEMPTS}"); do
  if curl -fsS "http://127.0.0.1:${APP_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${APP_PORT}/health" >/dev/null

BASE_URL="http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1" \
HEALTH_URL="http://127.0.0.1:${APP_PORT}/health" \
AUTH_BEARER="${token}" \
"${ROOT}/scripts/live-data-plane-regression.sh"

if [[ "${RUN_LIVE_LOAD}" == "true" ]]; then
  BASE_URL="http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1" \
  AUTH_BEARER="${token}" \
  REQUESTS="${REQUESTS:-600}" \
  CONCURRENCY="${CONCURRENCY:-32}" \
  LOAD_SUMMARY="${LIVE_LOAD_SUMMARY}" \
  "${ROOT}/scripts/live-load.sh"
fi
