#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RUN_ID="${RUN_ID:-$(date -u +%Y%m%dT%H%M%SZ)}"
POSTGREST_IMAGE="${POSTGREST_IMAGE:-postgrest/postgrest:v12.2.3}"
PG_IMAGE="${PG_IMAGE:-postgres:16-alpine}"
SHARED_IMAGE="${SHARED_IMAGE:-shared-rest:soak-${RUN_ID}}"
BUILD_SHARED_IMAGE="${BUILD_SHARED_IMAGE:-true}"
SHARED_COMPAT_PROFILE="${SHARED_COMPAT_PROFILE:-v12}"
SOAK_ITERATIONS="${SOAK_ITERATIONS:-300}"
SOAK_CONCURRENCY="${SOAK_CONCURRENCY:-8}"
SOAK_DURATION="${SOAK_DURATION:-}"
SOAK_DURATION_SECONDS="${SOAK_DURATION_SECONDS:-0}"
SOAK_CHECKPOINT_INTERVAL_SECONDS="${SOAK_CHECKPOINT_INTERVAL_SECONDS:-60}"
SOAK_MAX_LATENCY_SAMPLES="${SOAK_MAX_LATENCY_SAMPLES:-1000000}"
SOAK_LARGE_PROJECTS="${SOAK_LARGE_PROJECTS:-100}"
SOAK_TASKS_PER_PROJECT="${SOAK_TASKS_PER_PROJECT:-50}"
SOAK_TAGS="${SOAK_TAGS:-25}"
KEEP_CONTAINERS="${KEEP_CONTAINERS:-false}"
REPORT_JSON="${REPORT_JSON:-${ROOT}/tmp/native-shared-soak-compare-${RUN_ID}.json}"
REPORT_MD="${REPORT_MD:-${ROOT}/tmp/native-shared-soak-compare-${RUN_ID}.md}"
LOG_DIR="${LOG_DIR:-${ROOT}/tmp/native-shared-soak-compare-${RUN_ID}.logs}"
JWT_FIXTURE_FILE="${JWT_FIXTURE_FILE:-${ROOT}/tmp/native-shared-soak-jwt-${RUN_ID}.json}"

safe_id="$(printf '%s' "${RUN_ID}" | tr -c 'A-Za-z0-9_.-' '-')"
NETWORK="${NETWORK:-shared-rest-soak-${safe_id}}"
PG_CONTAINER="${PG_CONTAINER:-shared-rest-soak-pg-${safe_id}}"
NATIVE_CONTAINER="${NATIVE_CONTAINER:-shared-rest-soak-native-${safe_id}}"
SHARED_CONTAINER="${SHARED_CONTAINER:-shared-rest-soak-shared-${safe_id}}"

pick_free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

SHARED_PORT="${SHARED_PORT:-$(pick_free_port)}"
NATIVE_PORT="${NATIVE_PORT:-$(pick_free_port)}"
PG_PORT="${PG_PORT:-$(pick_free_port)}"

source_digest() {
  (
    cd "${ROOT}"
    find Dockerfile Makefile go.mod go.sum cmd internal scripts .dockerignore -type f -print \
      | LC_ALL=C sort \
      | while IFS= read -r file; do
          sha256sum "${file}"
        done \
      | sha256sum \
      | awk '{print $1}'
  )
}

require_tool() {
  local tool="$1"
  if ! command -v "${tool}" >/dev/null 2>&1; then
    echo "missing required tool: ${tool}" >&2
    exit 2
  fi
}

cleanup() {
  local status=$?
  trap - EXIT
  mkdir -p "${LOG_DIR}"
  docker logs "${SHARED_CONTAINER}" >"${LOG_DIR}/shared-rest.log" 2>&1 || true
  docker logs "${NATIVE_CONTAINER}" >"${LOG_DIR}/native-postgrest.log" 2>&1 || true
  docker logs "${PG_CONTAINER}" >"${LOG_DIR}/postgres.log" 2>&1 || true
  if [[ "${KEEP_CONTAINERS}" != "true" ]]; then
    docker rm -f "${SHARED_CONTAINER}" "${NATIVE_CONTAINER}" "${PG_CONTAINER}" >/dev/null 2>&1 || true
    docker network rm "${NETWORK}" >/dev/null 2>&1 || true
  fi
  rm -f "${JWT_FIXTURE_FILE}"
  exit "${status}"
}
trap cleanup EXIT

require_tool docker
require_tool psql
require_tool python3
require_tool sha256sum
require_tool curl
require_tool go

mkdir -p "${ROOT}/tmp" "${LOG_DIR}"

(
  cd "${ROOT}"
  GOTOOLCHAIN=auto go run ./scripts/tools/jwt-soak-fixture
) >"${JWT_FIXTURE_FILE}"
JWT_JWKS="$(python3 - "${JWT_FIXTURE_FILE}" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as handle:
    print(json.dumps(json.load(handle)["jwks"], separators=(",", ":")))
PY
)"

if [[ "${BUILD_SHARED_IMAGE}" == "true" ]]; then
  docker build -t "${SHARED_IMAGE}" "${ROOT}" >"${LOG_DIR}/shared-rest-docker-build.log" 2>&1
fi

docker rm -f "${SHARED_CONTAINER}" "${NATIVE_CONTAINER}" "${PG_CONTAINER}" >/dev/null 2>&1 || true
docker network rm "${NETWORK}" >/dev/null 2>&1 || true
docker network create "${NETWORK}" >/dev/null

docker run -d --name "${PG_CONTAINER}" --network "${NETWORK}" --network-alias pg \
  -e POSTGRES_PASSWORD=postgres \
  -p "127.0.0.1:${PG_PORT}:5432" \
  "${PG_IMAGE}" >/dev/null

for _ in $(seq 1 180); do
  if docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null

psql_root=(psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/postgres" -v ON_ERROR_STOP=1 -q)
for _ in $(seq 1 120); do
  if "${psql_root[@]}" -c "select 1" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
"${psql_root[@]}" <<'SQL'
do $$
begin
  if not exists (select 1 from pg_roles where rolname = 'anon') then
    create role anon nologin;
  end if;
  if not exists (select 1 from pg_roles where rolname = 'authenticated') then
    create role authenticated nologin;
  end if;
  if not exists (select 1 from pg_roles where rolname = 'service_role') then
    create role service_role nologin;
  end if;
end $$;
create database tenant_demo;
create database native_demo;
SQL

load_fixture() {
  local db="$1"
  psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${db}" \
    -v ON_ERROR_STOP=1 \
    -v large_projects="${SOAK_LARGE_PROJECTS}" \
    -v tasks_per_project="${SOAK_TASKS_PER_PROJECT}" \
    -v large_tags="${SOAK_TAGS}" \
    -q <<'SQL'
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

insert into projects values (1, 'core'), (2, 'edge'), (3, 'empty');
insert into tasks values
  (10, 1, 'design', null, '{"status":"open","rank":1}'::jsonb),
  (11, 1, 'build', 'ship it', '{"status":"closed","rank":2}'::jsonb),
  (12, 1, 'ship', 'release', '{"status":"open","rank":3}'::jsonb),
  (20, 2, 'deploy', 'prod', '{"status":"open","rank":4}'::jsonb);
alter table tasks add column search_vector tsvector generated always as (
  to_tsvector('english', title || ' ' || coalesce(details, ''))
) stored;
insert into tags values (100, 'api'), (101, 'go'), (102, 'ops');
insert into task_tags values (10, 100), (10, 101), (11, 101), (20, 102);

insert into projects
select 1000 + p, format('project-%s', p)
from generate_series(1, :large_projects) as p;

insert into tasks (id, project_id, title, details, metadata)
select
  (1000 + p) * 10000 + t,
  1000 + p,
  format('task-%s-%s', p, t),
  format('details for generated task %s/%s', p, t),
  jsonb_build_object(
    'status', case when t % 3 = 0 then 'closed' else 'open' end,
    'rank', t,
    'bucket', p % 10
  )
from generate_series(1, :large_projects) as p
cross join generate_series(1, :tasks_per_project) as t;

insert into tags
select 1000 + g, format('tag-%s', g)
from generate_series(1, :large_tags) as g;

insert into task_tags
select
  (1000 + p) * 10000 + t,
  1000 + ((p + t) % :large_tags) + 1
from generate_series(1, :large_projects) as p
cross join generate_series(1, :tasks_per_project) as t;

insert into task_tags
select
  (1000 + p) * 10000 + t,
  1000 + ((p + t + 7) % :large_tags) + 1
from generate_series(1, :large_projects) as p
cross join generate_series(1, :tasks_per_project) as t
where :large_tags > 1;

create or replace function project_task_summary(projects)
returns setof tasks
language sql
stable
as $$
  select * from tasks where project_id = $1.id order by id
$$;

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
}

load_fixture tenant_demo
load_fixture native_demo

docker run -d --name "${SHARED_CONTAINER}" --network "${NETWORK}" \
  -p "127.0.0.1:${SHARED_PORT}:3000" \
  -e AUTH_REQUIRED=false \
  -e "JWT_JWKS=${JWT_JWKS}" \
  -e POSTGREST_COMPAT_PROFILE="${SHARED_COMPAT_PROFILE}" \
  -e LISTEN_ADDR=:3000 \
  -e DB_HOST=pg \
  -e DB_PORT=5432 \
  -e DB_USER=postgres \
  -e DB_PASSWORD=postgres \
  -e DB_SSLMODE=disable \
  -e DB_NAME_TEMPLATE='tenant_{project_ref}' \
  -e DB_MAX_ROWS=0 \
  -e DB_AGGREGATES_ENABLED=true \
  -e DB_PLAN_ENABLED=true \
  -e PGRST_DB_TX_END=rollback-allow-override \
  -e OPENAPI_MODE=follow-privileges \
  -e DB_ROOT_SPEC= \
  -e TENANT_GUARD_SQL= \
  -e SCHEMA_CACHE_TTL=30s \
  "${SHARED_IMAGE}" >/dev/null

docker run -d --name "${NATIVE_CONTAINER}" --network "${NETWORK}" \
  -p "127.0.0.1:${NATIVE_PORT}:3000" \
  -e PGRST_DB_URI='postgres://postgres:postgres@pg:5432/native_demo?sslmode=disable' \
  -e PGRST_DB_SCHEMAS=public \
  -e PGRST_DB_ANON_ROLE=anon \
  -e "PGRST_JWT_SECRET=${JWT_JWKS}" \
  -e PGRST_DB_TX_END=rollback-allow-override \
  -e PGRST_DB_AGGREGATES_ENABLED=true \
  -e PGRST_DB_PLAN_ENABLED=true \
  "${POSTGREST_IMAGE}" >/dev/null

for _ in $(seq 1 180); do
  if curl -fsS "http://127.0.0.1:${SHARED_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -fsS "http://127.0.0.1:${SHARED_PORT}/health" >/dev/null

for _ in $(seq 1 180); do
  if curl -fsS "http://127.0.0.1:${NATIVE_PORT}/" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -fsS "http://127.0.0.1:${NATIVE_PORT}/" >/dev/null

SHARED_BASE="http://127.0.0.1:${SHARED_PORT}/p/demo/rest/v1" \
NATIVE_BASE="http://127.0.0.1:${NATIVE_PORT}" \
RUN_ID="${RUN_ID}" \
SOURCE_DIGEST="$(source_digest)" \
POSTGREST_IMAGE="${POSTGREST_IMAGE}" \
SHARED_IMAGE="${SHARED_IMAGE}" \
SHARED_COMPAT_PROFILE="${SHARED_COMPAT_PROFILE}" \
PG_IMAGE="${PG_IMAGE}" \
SOAK_ITERATIONS="${SOAK_ITERATIONS}" \
SOAK_CONCURRENCY="${SOAK_CONCURRENCY}" \
SOAK_DURATION="${SOAK_DURATION}" \
SOAK_DURATION_SECONDS="${SOAK_DURATION_SECONDS}" \
SOAK_CHECKPOINT_INTERVAL_SECONDS="${SOAK_CHECKPOINT_INTERVAL_SECONDS}" \
SOAK_MAX_LATENCY_SAMPLES="${SOAK_MAX_LATENCY_SAMPLES}" \
SOAK_LARGE_PROJECTS="${SOAK_LARGE_PROJECTS}" \
SOAK_TASKS_PER_PROJECT="${SOAK_TASKS_PER_PROJECT}" \
SOAK_TAGS="${SOAK_TAGS}" \
JWT_FIXTURE_FILE="${JWT_FIXTURE_FILE}" \
REPORT_JSON="${REPORT_JSON}" \
REPORT_MD="${REPORT_MD}" \
LOG_DIR="${LOG_DIR}" \
python3 - <<'PY'
import concurrent.futures
import json
import os
import random
import statistics
import sys
import time
import urllib.error
import urllib.request
from collections import Counter, defaultdict
from pathlib import Path

SHARED_BASE = os.environ["SHARED_BASE"].rstrip("/")
NATIVE_BASE = os.environ["NATIVE_BASE"].rstrip("/")
REPORT_JSON = Path(os.environ["REPORT_JSON"])
REPORT_MD = Path(os.environ["REPORT_MD"])
SOAK_ITERATIONS = int(os.environ["SOAK_ITERATIONS"])
SOAK_CONCURRENCY = int(os.environ["SOAK_CONCURRENCY"])
SOAK_DURATION_RAW = os.environ["SOAK_DURATION"]
SOAK_DURATION_SECONDS = int(os.environ["SOAK_DURATION_SECONDS"] or "0")
SOAK_CHECKPOINT_INTERVAL_SECONDS = int(os.environ["SOAK_CHECKPOINT_INTERVAL_SECONDS"])
SOAK_MAX_LATENCY_SAMPLES = int(os.environ["SOAK_MAX_LATENCY_SAMPLES"])
JWT_FIXTURE = json.loads(Path(os.environ["JWT_FIXTURE_FILE"]).read_text())
JWT_TOKENS = JWT_FIXTURE["tokens"]
JWT_TAMPERED_TOKENS = JWT_FIXTURE["tampered_tokens"]


def parse_duration(raw, fallback):
    if fallback > 0:
        return fallback
    raw = raw.strip().lower()
    if not raw:
        return 0
    units = {"s": 1, "m": 60, "h": 3600}
    if raw[-1:] in units:
        return int(float(raw[:-1]) * units[raw[-1]])
    return int(float(raw))


SOAK_DURATION_TARGET_SECONDS = parse_duration(SOAK_DURATION_RAW, SOAK_DURATION_SECONDS)


def request(base, case):
    url = base + case["path"]
    data = case.get("body")
    if isinstance(data, str):
        data = data.encode("utf-8")
    req = urllib.request.Request(
        url,
        data=data,
        headers=case.get("headers") or {},
        method=case.get("method", "GET"),
    )
    start = time.perf_counter()
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            status = resp.status
            headers = {k.lower(): v for k, v in resp.headers.items()}
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        status = exc.code
        headers = {k.lower(): v for k, v in exc.headers.items()}
        raw = exc.read()
    elapsed = time.perf_counter() - start
    text = raw.decode("utf-8", errors="replace")
    parsed = None
    if text:
        try:
            parsed = json.loads(text)
        except Exception:
            parsed = None
    return {
        "status": status,
        "headers": headers,
        "body": text,
        "json": parsed,
        "elapsed_seconds": elapsed,
    }


def content_type(resp):
    return (resp["headers"].get("content-type") or "").split(";", 1)[0].strip().lower()


def allow_set(resp):
    return {part.strip().upper() for part in (resp["headers"].get("allow") or "").split(",") if part.strip()}


def pct(values, q):
    if not values:
        return 0.0
    values = sorted(values)
    idx = max(0, min(len(values) - 1, int(len(values) * q) - 1))
    return values[idx]


def short_resp(resp):
    body = resp["json"] if resp["json"] is not None else resp["body"][:500]
    headers = {}
    for name in ("content-type", "content-range", "preference-applied", "allow", "www-authenticate", "proxy-status"):
        if name in resp["headers"]:
            headers[name] = resp["headers"][name]
    return {"status": resp["status"], "headers": headers, "body": body}


def compatibility_headers(resp):
    names = ("content-type", "content-range", "preference-applied", "allow")
    return {name: resp["headers"][name] for name in names if name in resp["headers"]}


def compare(case, shared, native):
    mode = case.get("mode", "json_equal")
    if mode == "auth_rejected":
        auth_headers = ("content-type", "www-authenticate", "proxy-status")
        ok = (
            shared["status"] == 401
            and native is not None
            and native["status"] == 401
            and shared["json"] == native["json"]
            and all(shared["headers"].get(name) == native["headers"].get(name) for name in auth_headers)
        )
        return ok, "" if ok else "tampered JWT rejection response mismatch"
    if mode == "json_equal":
        ok = (
            shared["status"] == native["status"]
            and shared["json"] == native["json"]
            and compatibility_headers(shared) == compatibility_headers(native)
        )
        return ok, "" if ok else "status/json/compatibility-header mismatch"
    if mode == "text_equal":
        ok = (
            shared["status"] == native["status"]
            and shared["body"].rstrip("\n") == native["body"].rstrip("\n")
            and compatibility_headers(shared) == compatibility_headers(native)
        )
        return ok, "" if ok else "status/text/compatibility-header mismatch"
    if mode == "head_equal":
        ok = (
            shared["status"] == native["status"]
            and shared["body"] == native["body"] == ""
            and compatibility_headers(shared) == compatibility_headers(native)
        )
        return ok, "" if ok else "HEAD status/body/compatibility-header mismatch"
    if mode == "options_allow":
        expected = {"GET", "HEAD", "POST", "PATCH", "DELETE"}
        ok = (
            shared["status"] == native["status"]
            and shared["body"] == native["body"]
            and compatibility_headers(shared) == compatibility_headers(native)
            and expected.issubset(allow_set(shared))
        )
        return ok, "" if ok else "OPTIONS status/body/compatibility-header mismatch"
    if mode == "plan_shape":
        def has_plan(resp):
            data = resp["json"]
            return resp["status"] == 200 and isinstance(data, list) and bool(data) and "Plan" in data[0]
        ok = has_plan(shared) and has_plan(native) and compatibility_headers(shared) == compatibility_headers(native)
        return ok, "" if ok else "plan JSON shape/compatibility-header mismatch"
    raise ValueError(f"unknown compare mode: {mode}")


cases = [
    {"name": "openapi_root", "path": "/", "headers": {"Accept": "application/openapi+json"}},
    {"name": "relation_get", "path": "/projects?select=id,name&order=id.asc"},
    {"name": "filter_order_limit", "path": "/tasks?select=id,title&project_id=eq.1&order=id.desc&limit=2"},
    {"name": "standard_range", "path": "/tasks?select=id,title&order=id.asc", "headers": {"Range-Unit": "items", "Range": "0-1"}, "compare_headers": ["content-range"]},
    {"name": "head_count", "method": "HEAD", "path": "/tasks?select=id&order=id.asc", "headers": {"Prefer": "count=exact"}, "mode": "head_equal"},
    {"name": "to_one_embed", "path": "/tasks?select=id,title,projects(id,name)&id=eq.10"},
    {"name": "to_many_embed", "path": "/projects?select=id,name,tasks(id,title)&id=eq.1&tasks.order=id.asc"},
    {"name": "many_to_many_embed", "path": "/tasks?select=id,title,tags(id,name)&id=eq.10&tags.order=id.asc"},
    {"name": "computed_relationship", "path": "/projects?select=id,project_task_summary(id,title)&id=eq.1"},
    {"name": "json_path", "path": "/tasks?select=id,title,metadata-%3E%3Estatus&metadata-%3E%3Estatus=eq.open&order=id.asc"},
    {"name": "fts", "path": "/tasks?select=id,title&search_vector=fts(english).build"},
    {"name": "aggregate", "path": "/tasks?select=project_id,count()&project_id=eq.1"},
    {"name": "singular_object", "path": "/tasks?select=id,title,details&id=eq.10", "headers": {"Accept": "application/vnd.pgrst.object+json"}},
    {"name": "null_stripped", "path": "/tasks?select=id,title,details&id=eq.10", "headers": {"Accept": "application/vnd.pgrst.object+json;nulls=stripped"}},
    {"name": "csv", "path": "/tasks?select=id,title&id=eq.10", "headers": {"Accept": "text/csv"}, "mode": "text_equal"},
    {"name": "rpc_scalar", "path": "/rpc/sayhello?name=world"},
    {"name": "rpc_embed", "path": "/rpc/search_tasks?term=build&select=id,title,projects(id,name)"},
    {"name": "options", "method": "OPTIONS", "path": "/tasks", "mode": "options_allow"},
    {"name": "large_offset_page", "path": "/tasks?select=id,project_id,title&order=id.asc&limit=25&offset=10"},
    {"name": "generated_project_filter", "path": "/tasks?select=id,title&project_id=eq.1001&order=id.asc&limit=5"},
    {"name": "generated_to_many_embed_limit", "path": "/projects?select=id,name,tasks(id,title)&id=eq.1001&tasks.order=id.asc&tasks.limit=3&tasks.offset=2"},
    {"name": "generated_many_to_many_embed", "path": "/tasks?select=id,title,tags(id,name)&id=eq.10010001&tags.order=id.asc"},
    {"name": "empty_embed_is_null", "path": "/projects?select=id,tasks()&tasks=is.null&order=id.asc"},
    {"name": "embed_not_null", "path": "/projects?select=id,tasks(id)&tasks=not.is.null&order=id.asc&limit=5"},
    {"name": "generated_aggregate", "path": "/tasks?select=project_id,count(),id.max()&project_id=gte.1001&project_id=lte.1010&order=project_id.asc"},
    {"name": "generated_fts", "path": "/tasks?select=id,title&project_id=eq.1001&search_vector=fts(english).details&order=id.asc&limit=5"},
    {"name": "in_filter", "path": "/projects?select=id,name&id=in.(1,2,1001,1002)&order=id.asc"},
    {"name": "is_null", "path": "/tasks?select=id,details&details=is.null&order=id.asc"},
    {"name": "exact_count_range", "path": "/tasks?select=id&order=id.asc&limit=1", "headers": {"Prefer": "count=exact"}, "compare_headers": ["content-range"]},
    {"name": "embedded_filter", "path": "/projects?select=id,tasks(id,title)&id=eq.1001&tasks.title=like.task-1-1*&tasks.order=id.asc"},
    {"name": "json_path_order", "path": "/tasks?select=id,metadata-%3E%3Erank&project_id=eq.1001&order=metadata-%3E%3Erank.desc&limit=5"},
    {"name": "rpc_set_filter_generated", "path": "/rpc/search_tasks?term=task-1-&select=id,title&order=id.asc&limit=5"},
    {
        "name": "insert_representation_rollback",
        "method": "POST",
        "path": "/tasks?select=id,title,metadata",
        "headers": {"Content-Type": "application/json", "Prefer": "tx=rollback,return=representation"},
        "body": '{"id":90,"project_id":1,"title":"inserted","metadata":{"status":"open","rank":90}}',
    },
    {
        "name": "patch_representation_rollback",
        "method": "PATCH",
        "path": "/tasks?id=eq.10&select=id,title",
        "headers": {"Content-Type": "application/json", "Prefer": "tx=rollback,return=representation"},
        "body": '{"title":"patched"}',
    },
    {
        "name": "delete_representation_rollback",
        "method": "DELETE",
        "path": "/tasks?id=eq.11&select=id,title",
        "headers": {"Prefer": "tx=rollback,return=representation"},
    },
    {"name": "plan_json", "path": "/tasks?select=id,title&id=eq.10", "headers": {"Accept": 'application/vnd.pgrst.plan+json; for="application/json"'}, "mode": "plan_shape"},
]

jwt_path = "/tasks?select=id,title&id=eq.10"
for algorithm in ("RS256", "ES256", "ES384", "ES512", "Ed25519", "Ed448"):
    cases.append({
        "name": f"jwt_{algorithm.lower()}_valid",
        "path": jwt_path,
        "headers": {"Authorization": "Bearer " + JWT_TOKENS[algorithm]},
        "scope": "parity",
        "soak": True,
    })
    cases.append({
        "name": f"jwt_{algorithm.lower()}_tampered",
        "path": jwt_path,
        "headers": {"Authorization": "Bearer " + JWT_TAMPERED_TOKENS[algorithm]},
        "mode": "auth_rejected",
        "scope": "parity",
        "soak": True,
    })

for algorithm in ("PS256", "PS384", "PS512"):
    cases.append({
        "name": f"jwt_{algorithm.lower()}_valid",
        "path": jwt_path,
        "headers": {"Authorization": "Bearer " + JWT_TOKENS[algorithm]},
        "scope": "parity",
        "soak": True,
    })
    cases.append({
        "name": f"jwt_{algorithm.lower()}_tampered",
        "path": jwt_path,
        "headers": {"Authorization": "Bearer " + JWT_TAMPERED_TOKENS[algorithm]},
        "mode": "auth_rejected",
        "scope": "parity",
        "soak": True,
    })

functional = []
for case in cases:
    shared = request(SHARED_BASE, case)
    native = request(NATIVE_BASE, case)
    ok, reason = compare(case, shared, native)
    result = {
        "name": case["name"],
        "method": case.get("method", "GET"),
        "path": case["path"],
        "mode": case.get("mode", "json_equal"),
        "scope": case.get("scope", "parity"),
        "passed": ok,
        "reason": reason,
        "shared": short_resp(shared),
        "native": short_resp(native),
        "latency_seconds": {
            "shared": round(shared["elapsed_seconds"], 6),
            "native": round(native["elapsed_seconds"], 6),
        },
    }
    functional.append(result)

soak_cases = [
    case for case in cases
    if case.get("soak", (
        case.get("method", "GET") == "GET"
        and case.get("mode", "json_equal") in ("json_equal", "text_equal")
    ))
]


def soak_one(index):
    case = soak_cases[index % len(soak_cases)]
    scope = case.get("scope", "parity")
    try:
        shared = request(SHARED_BASE, case)
        native = request(NATIVE_BASE, case) if scope == "parity" else None
        ok, reason = compare(case, shared, native)
        return {
            "case": case["name"],
            "scope": scope,
            "passed": ok,
            "reason": reason,
            "shared_status": shared["status"],
            "native_status": native["status"] if native is not None else None,
            "shared_latency": shared["elapsed_seconds"],
            "native_latency": native["elapsed_seconds"] if native is not None else None,
            "shared": short_resp(shared) if not ok else None,
            "native": short_resp(native) if not ok and native is not None else None,
        }
    except Exception as exc:
        return {
            "case": case["name"],
            "scope": scope,
            "passed": False,
            "reason": f"request exception: {exc}",
            "shared_status": 0,
            "native_status": 0 if scope == "parity" else None,
            "shared_latency": 0.0,
            "native_latency": 0.0 if scope == "parity" else None,
            "shared": None,
            "native": None,
        }


def latency_summary(values, observations):
    return {
        "observations": observations,
        "sample_count": len(values),
        "p50_seconds": round(statistics.median(values), 4) if values else 0.0,
        "p95_seconds": round(pct(values, 0.95), 4),
        "p99_seconds": round(pct(values, 0.99), 4),
        "max_seconds": round(max(values), 4) if values else 0.0,
    }

soak_started_wall = time.time()
soak_started_mono = time.monotonic()
duration_mode = SOAK_DURATION_TARGET_SECONDS > 0
deadline = soak_started_mono + SOAK_DURATION_TARGET_SECONDS if duration_mode else None
target_label = f"{SOAK_DURATION_TARGET_SECONDS}s" if duration_mode else str(SOAK_ITERATIONS)
completed = 0
passed = 0
failed = 0
submitted = 0
case_counts = Counter()
case_failures = Counter()
scope_counts = Counter()
scope_failures = Counter()
service_request_counts = Counter()
status_counts = {"shared": Counter(), "native": Counter()}
first_failures = []
latency_samples = {"shared": [], "native": [], "shared_extension": []}
latency_seen = {"shared": 0, "native": 0, "shared_extension": 0}
failed_functional = [r for r in functional if not r["passed"]]


def sample_latency(name, value):
    latency_seen[name] += 1
    seen = latency_seen[name]
    samples = latency_samples[name]
    if len(samples) < SOAK_MAX_LATENCY_SAMPLES:
        samples.append(value)
        return
    slot = random.randint(1, seen)
    if slot <= SOAK_MAX_LATENCY_SAMPLES:
        samples[slot - 1] = value


def record_soak(result):
    global completed, passed, failed
    completed += 1
    case_counts[result["case"]] += 1
    scope_counts[result["scope"]] += 1
    service_request_counts["shared"] += 1
    status_counts["shared"][str(result["shared_status"])] += 1
    if result["scope"] == "parity":
        service_request_counts["native"] += 1
        status_counts["native"][str(result["native_status"])] += 1
        sample_latency("shared", result["shared_latency"])
        sample_latency("native", result["native_latency"])
    else:
        sample_latency("shared_extension", result["shared_latency"])
    if result["passed"]:
        passed += 1
    else:
        failed += 1
        case_failures[result["case"]] += 1
        scope_failures[result["scope"]] += 1
        if len(first_failures) < 50:
            first_failures.append(result)


def should_submit():
    if duration_mode:
        return time.monotonic() < deadline
    return submitted < SOAK_ITERATIONS


def build_summary(run_status):
    elapsed = time.monotonic() - soak_started_mono
    final_pass = (
        run_status == "complete"
        and not failed_functional
        and failed == 0
        and (duration_mode or completed == SOAK_ITERATIONS)
    )
    summary = {
        "run_id": os.environ["RUN_ID"],
        "generated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "run_status": run_status,
        "status": "pass" if final_pass else ("running" if run_status == "running" else "fail"),
        "source_digest": os.environ["SOURCE_DIGEST"],
        "services": {
            "shared": {
                "image": os.environ["SHARED_IMAGE"],
                "base_url": SHARED_BASE,
                "compat_profile": os.environ["SHARED_COMPAT_PROFILE"],
            },
            "native": {"image": os.environ["POSTGREST_IMAGE"], "base_url": NATIVE_BASE},
            "postgres": {"image": os.environ["PG_IMAGE"]},
        },
        "fixture": {
            "large_projects": int(os.environ["SOAK_LARGE_PROJECTS"]),
            "tasks_per_project": int(os.environ["SOAK_TASKS_PER_PROJECT"]),
            "large_tags": int(os.environ["SOAK_TAGS"]),
        },
        "functional": {
            "total": len(functional),
            "passed": sum(1 for r in functional if r["passed"]),
            "failed": sum(1 for r in functional if not r["passed"]),
            "parity_total": sum(1 for r in functional if r["scope"] == "parity"),
            "parity_passed": sum(1 for r in functional if r["scope"] == "parity" and r["passed"]),
            "shared_extension_total": sum(1 for r in functional if r["scope"] == "shared_extension"),
            "shared_extension_passed": sum(
                1 for r in functional if r["scope"] == "shared_extension" and r["passed"]
            ),
            "results": functional,
        },
        "jwt_coverage": {
            "native_parity_algorithms": [
                "RS256", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "Ed25519", "Ed448"
            ],
            "shared_extension_algorithms": [],
            "valid_and_tampered_tokens": True,
        },
        "soak": {
            "mode": "duration" if duration_mode else "iterations",
            "target": target_label,
            "target_duration_seconds": SOAK_DURATION_TARGET_SECONDS if duration_mode else 0,
            "target_iterations": 0 if duration_mode else SOAK_ITERATIONS,
            "concurrency": SOAK_CONCURRENCY,
            "elapsed_seconds": round(elapsed, 3),
            "started_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(soak_started_wall)),
            "completed": completed,
            "submitted": submitted,
            "passed": passed,
            "failed": failed,
            "case_counts": dict(sorted(case_counts.items())),
            "case_failures": dict(sorted(case_failures.items())),
            "scope_counts": dict(sorted(scope_counts.items())),
            "scope_failures": dict(sorted(scope_failures.items())),
            "service_request_counts": dict(sorted(service_request_counts.items())),
            "status_counts": {
                "shared": dict(sorted(status_counts["shared"].items())),
                "native": dict(sorted(status_counts["native"].items())),
            },
            "shared_latency": latency_summary(latency_samples["shared"], latency_seen["shared"]),
            "native_latency": latency_summary(latency_samples["native"], latency_seen["native"]),
            "shared_extension_latency": latency_summary(
                latency_samples["shared_extension"], latency_seen["shared_extension"]
            ),
            "first_failures": first_failures,
        },
        "log_dir": os.environ["LOG_DIR"],
    }
    return summary


def write_reports(run_status):
    summary = build_summary(run_status)
    REPORT_JSON.parent.mkdir(parents=True, exist_ok=True)
    REPORT_JSON.write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")

    lines = [
        "# Native PostgREST vs shared-rest Soak Compare",
        "",
        f"- Status: `{summary['status']}`",
        f"- Run status: `{summary['run_status']}`",
        f"- Run ID: `{summary['run_id']}`",
        f"- Generated at: `{summary['generated_at']}`",
        f"- Source digest: `{summary['source_digest']}`",
        f"- Native image: `{summary['services']['native']['image']}`",
        f"- shared-rest image: `{summary['services']['shared']['image']}`",
        f"- Fixture: `{summary['fixture']['large_projects']}` generated projects, `{summary['fixture']['tasks_per_project']}` tasks/project, `{summary['fixture']['large_tags']}` generated tags",
        f"- Functional: `{summary['functional']['passed']}/{summary['functional']['total']}` passed",
        f"- Functional parity: `{summary['functional']['parity_passed']}/{summary['functional']['parity_total']}` passed",
        f"- Functional shared extensions: `{summary['functional']['shared_extension_passed']}/{summary['functional']['shared_extension_total']}` passed",
        f"- Soak mode: `{summary['soak']['mode']}` target `{summary['soak']['target']}` at concurrency `{SOAK_CONCURRENCY}`",
        f"- Soak progress: `{summary['soak']['passed']}/{summary['soak']['completed']}` passed, `{summary['soak']['failed']}` failed, elapsed `{summary['soak']['elapsed_seconds']}` seconds",
        f"- Soak scopes: parity `{summary['soak']['scope_counts'].get('parity', 0)}`, shared extensions `{summary['soak']['scope_counts'].get('shared_extension', 0)}`",
        f"- Service requests: shared `{summary['soak']['service_request_counts'].get('shared', 0)}`, native `{summary['soak']['service_request_counts'].get('native', 0)}`",
        "",
        "## Functional Cases",
        "",
        "| Case | Scope | Method | Result | Shared status/latency | Native status/latency |",
        "| --- | --- | --- | --- | ---: | ---: |",
    ]
    for item in functional:
        result = "PASS" if item["passed"] else "FAIL"
        lines.append(
            f"| `{item['name']}` | `{item['scope']}` | `{item['method']}` | `{result}` | "
            f"{item['shared']['status']} / {item['latency_seconds']['shared']:.4f}s | "
            f"{item['native']['status']} / {item['latency_seconds']['native']:.4f}s |"
        )
    lines += [
        "",
        "## Soak Latency",
        "",
        "| Service | observations | sample | p50 | p95 | p99 | max |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    for name, key in (
        ("shared parity", "shared_latency"),
        ("native parity", "native_latency"),
        ("shared extension", "shared_extension_latency"),
    ):
        lat = summary["soak"][key]
        lines.append(
            f"| `{name}` | {lat['observations']} | {lat['sample_count']} | "
            f"{lat['p50_seconds']:.4f}s | {lat['p95_seconds']:.4f}s | "
            f"{lat['p99_seconds']:.4f}s | {lat['max_seconds']:.4f}s |"
        )
    lines += [
        "",
        "## Soak Case Counts",
        "",
        "| Case | Count | Failures |",
        "| --- | ---: | ---: |",
    ]
    for case_name, count in sorted(case_counts.items()):
        lines.append(f"| `{case_name}` | {count} | {case_failures.get(case_name, 0)} |")
    lines += ["", "## Differences", ""]
    if not failed_functional and not first_failures:
        lines.append("No unexpected functional or soak response differences have been detected so far.")
    else:
        for item in failed_functional[:20]:
            lines.append(f"- Functional `{item['name']}`: {item['reason']}")
        for item in first_failures[:20]:
            lines.append(f"- Soak `{item['case']}`: {item['reason']}")
    extension_results = [item for item in functional if item["scope"] == "shared_extension"]
    if extension_results:
        lines += ["", "## Expected Capability Differences", ""]
        lines.append("RSA-PSS is validated as a shared-rest extension; native v12 responses are observational only.")
        for item in extension_results:
            lines.append(
                f"- `{item['name']}`: shared `{item['shared']['status']}`, native v12 `{item['native']['status']}`"
            )
    lines += [
        "",
        "## Artifacts",
        "",
        f"- JSON: `{REPORT_JSON}`",
        f"- Logs: `{summary['log_dir']}`",
    ]
    REPORT_MD.write_text("\n".join(lines) + "\n")
    return summary


with concurrent.futures.ThreadPoolExecutor(max_workers=SOAK_CONCURRENCY) as pool:
    pending = set()
    next_checkpoint = time.monotonic() + SOAK_CHECKPOINT_INTERVAL_SECONDS
    while should_submit() or pending:
        while len(pending) < SOAK_CONCURRENCY and should_submit():
            pending.add(pool.submit(soak_one, submitted))
            submitted += 1
        if not pending:
            break
        done, pending = concurrent.futures.wait(
            pending,
            timeout=1,
            return_when=concurrent.futures.FIRST_COMPLETED,
        )
        for future in done:
            record_soak(future.result())
        now = time.monotonic()
        if now >= next_checkpoint:
            checkpoint = write_reports("running")
            print(
                "native/shared soak checkpoint "
                f"status={checkpoint['status']} completed={completed} failed={failed} "
                f"elapsed={checkpoint['soak']['elapsed_seconds']}s",
                flush=True,
            )
            next_checkpoint = now + SOAK_CHECKPOINT_INTERVAL_SECONDS

summary = write_reports("complete")
print(
    "native/shared soak compare "
    f"status={summary['status']} functional={summary['functional']['passed']}/{summary['functional']['total']} "
    f"soak={summary['soak']['passed']}/{summary['soak']['completed']} target={summary['soak']['target']}",
    flush=True,
)
print(f"json_report={REPORT_JSON}")
print(f"markdown_report={REPORT_MD}")
if summary["status"] != "pass":
    sys.exit(1)
PY

ln -sf "$(basename "${REPORT_JSON}")" "${ROOT}/tmp/native-shared-soak-compare.latest.json"
ln -sf "$(basename "${REPORT_MD}")" "${ROOT}/tmp/native-shared-soak-compare.latest.md"
