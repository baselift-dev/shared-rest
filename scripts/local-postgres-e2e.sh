#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/shared-rest"
PG_CONTAINER="${PG_CONTAINER:-shared-rest-e2e-pg}"
PG_PORT="${PG_PORT:-55432}"
APP_PORT="${APP_PORT:-31180}"
APP_LOG="${ROOT}/tmp/local-postgres-e2e-app.log"
MASTER_SECRET="${MASTER_SECRET:-master}"
PROJECT_REF="${PROJECT_REF:-demo}"
DB_NAME="tenant_${PROJECT_REF}"

cleanup() {
  if [[ -n "${app_pid:-}" ]]; then
    kill "${app_pid}" >/dev/null 2>&1 || true
  fi
  docker rm -f "${PG_CONTAINER}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

mkdir -p "${ROOT}/tmp"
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

psql_tenant=(psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}" -v ON_ERROR_STOP=1 -q)
"${psql_tenant[@]}" <<'SQL'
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
  priority integer not null default 7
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
create table only_pk (
  id integer primary key
);
create table timestamps (
  id integer primary key,
  t timestamptz not null
);

insert into projects values (1, 'core'), (2, 'empty');
insert into tasks values (10, 1, 'design', null), (11, 1, 'build', 'ship it');
alter table tasks add column search_vector tsvector generated always as (
  to_tsvector('english', title || ' ' || coalesce(details, ''))
) stored;
alter table tasks add column metadata jsonb not null default '{}'::jsonb;
update tasks set metadata = '{"status":"open","rank":1}'::jsonb where id = 10;
update tasks set metadata = '{"status":"closed","rank":2}'::jsonb where id = 11;
update tasks set priority = 3 where id = 10;
insert into tags values (100, 'api'), (101, 'go');
insert into task_tags values (10, 100), (10, 101), (11, 101);
insert into only_pk values (1);
insert into timestamps values
  (1, '2023-10-18 12:37:59.611+00'),
  (2, '2023-10-18 14:37:59.611+00'),
  (3, '2023-10-18 16:37:59.611+00');

create or replace function search_tasks(term text)
returns setof tasks
language sql
stable
as $$
  select * from tasks where title ilike '%' || term || '%' order by id
$$;

create or replace function project_task_summary(projects)
returns setof tasks
language sql
stable
as $$
  select * from tasks where project_id = $1.id order by id
$$;

create or replace function sayhello(name text)
returns text
language sql
stable
as $$
  select 'Hello, ' || name
$$;

create or replace function variadic_param(VARIADIC v text[] default array[]::text[])
returns text[]
language sql
stable
as $$
  select coalesce(v, array[]::text[])
$$;

create or replace function sayhello_variadic(name text, VARIADIC v text[] default array[]::text[])
returns text
language sql
stable
as $$
  select 'Hello, ' || name
$$;

create domain "text/plain" as text;
create domain "text/xml" as xml;
create domain "application/octet-stream" as bytea;
create domain "application/openapi+json" as json;

create or replace function root()
returns "application/openapi+json"
language sql
stable
as $$
  select '{"swagger":"2.0","info":{"title":"shared-rest root spec"}}'::json::"application/openapi+json"
$$;

create or replace function tasks_plain_sfunc(state "text/plain", item tasks)
returns "text/plain"
language sql
immutable
as $$
  select case
    when state is null or state::text = '' then (item.id::text || ':' || item.title)::"text/plain"
    else (state::text || E'\n' || item.id::text || ':' || item.title)::"text/plain"
  end
$$;

drop aggregate if exists tasks_plain(tasks);
create aggregate tasks_plain(tasks) (
  sfunc = tasks_plain_sfunc,
  stype = "text/plain",
  initcond = ''
);

create or replace function welcome_plain()
returns "text/plain"
language sql
stable
as $$
  select 'welcome-media'::"text/plain"
$$;

create or replace function echo_raw_json(json)
returns json
language sql
stable
as $$
  select $1
$$;

create or replace function echo_raw_plain(text)
returns "text/plain"
language sql
stable
as $$
  select $1::"text/plain"
$$;

create or replace function echo_raw_xml(pg_catalog.xml)
returns "text/xml"
language sql
stable
as $$
  select $1::"text/xml"
$$;

create or replace function echo_raw_bytes(bytea)
returns "application/octet-stream"
language sql
stable
as $$
  select $1::"application/octet-stream"
$$;

create or replace function overloaded_raw_rpc(json)
returns json
language sql
stable
as $$
  select $1
$$;

create or replace function overloaded_raw_rpc()
returns int
language sql
stable
as $$
  select 1
$$;

create or replace function overloaded_raw_rpc(x int, y int)
returns int
language sql
stable
as $$
  select x + y
$$;

create or replace function overloaded_default_rpc(opt_param text default 'fallback')
returns text
language sql
stable
as $$
  select opt_param
$$;

create or replace function overloaded_default_rpc(must_param int)
returns int
language sql
stable
as $$
  select must_param
$$;

create or replace function overloaded_default_rpc(a int, opt_param text default 'tail')
returns text
language sql
stable
as $$
  select a::text || ':' || opt_param
$$;

create or replace function overloaded_default_rpc(a int, must_param int)
returns int
language sql
stable
as $$
  select a + must_param
$$;

create or replace function guc_response()
returns json
language plpgsql
volatile
as $$
begin
  perform set_config('response.headers', '[{"X-Guc-Test":"one"},{"X-Guc-Test":"two"},{"Content-Type":"application/custom+json"}]', true);
  perform set_config('response.status', '202', true);
  return '{"ok":true}'::json;
end;
$$;

create or replace function bad_guc_headers()
returns json
language plpgsql
volatile
as $$
begin
  perform set_config('response.headers', '[{"X-Guc-Test":1}]', true);
  return '{"ok":true}'::json;
end;
$$;

create or replace function bad_guc_status()
returns json
language plpgsql
volatile
as $$
begin
  perform set_config('response.status', 'not-a-status', true);
  return '{"ok":true}'::json;
end;
$$;

create or replace function raise_pt402()
returns json
language plpgsql
volatile
as $$
begin
  raise sqlstate 'PT402' using message = 'Payment Required', detail = 'Quota exceeded', hint = 'Upgrade your plan';
end;
$$;

create or replace function raise_pgrst()
returns json
language plpgsql
volatile
as $$
begin
  raise sqlstate 'PGRST' using
    message = '{"code":"123","message":"ABC","details":"DEF","hint":"XYZ"}',
    detail = '{"status":332,"headers":{"X-Header":"str"}}';
end;
$$;

create or replace function raise_bad_pgrst()
returns json
language plpgsql
volatile
as $$
begin
  raise sqlstate 'PGRST' using
    message = 'INVALID',
    detail = '{"status":400,"headers":{}}';
end;
$$;

create or replace function reset_tasks()
returns void
language plpgsql
volatile
as $$
begin
  perform 1;
end;
$$;

create or replace function isolation_level()
returns text
language sql
stable
set default_transaction_isolation = 'serializable'
as $$
  select current_setting('transaction_isolation')
$$;

grant usage on schema public, auth to anon, authenticated, service_role;
grant select, insert, update, delete on all tables in schema public to anon, authenticated, service_role;
grant execute on all functions in schema public, auth to anon, authenticated, service_role;

create table private_notes (
  id integer primary key,
  body text not null
);
insert into private_notes values (1, 'authenticated-only');
grant select on private_notes to authenticated;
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

anon_token="$(
python3 - <<PY
import base64, hashlib, hmac, json, time
master = ${MASTER_SECRET@Q}
ref = ${PROJECT_REF@Q}
derived = base64.urlsafe_b64encode(hmac.new(master.encode(), ("supabase-shared-project-jwt:" + ref).encode(), hashlib.sha256).digest()).rstrip(b"=")
header = base64.urlsafe_b64encode(b'{"alg":"HS256","typ":"JWT"}').rstrip(b"=")
payload = base64.urlsafe_b64encode(json.dumps({"role":"anon","exp":int(time.time())+3600}, separators=(",",":")).encode()).rstrip(b"=")
unsigned = header + b"." + payload
sig = base64.urlsafe_b64encode(hmac.new(derived, unsigned, hashlib.sha256).digest()).rstrip(b"=")
print((unsigned + b"." + sig).decode())
PY
)"

AUTH_REQUIRED=true \
POSTGREST_COMPAT_PROFILE=v15 \
SHARED_JWT_MASTER_SECRET="${MASTER_SECRET}" \
LISTEN_ADDR="127.0.0.1:${APP_PORT}" \
DB_HOST=127.0.0.1 \
DB_PORT="${PG_PORT}" \
DB_USER=postgres \
DB_PASSWORD=postgres \
DB_SSLMODE=disable \
DB_MAX_ROWS=1 \
DB_TX_END=commit-allow-override \
DB_AGGREGATES_ENABLED=true \
DB_PLAN_ENABLED=true \
OPENAPI_MODE=follow-privileges \
DB_ROOT_SPEC= \
DB_CHANNEL_ENABLED=true \
DB_CHANNEL_DSN="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}?sslmode=disable" \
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

api_get() {
  local url="$1"
  local body status
  body="$(mktemp)"
  status="$(curl -sS -o "${body}" -w '%{http_code}' -H "Authorization: Bearer ${token}" "${url}")"
  if [[ "${status}" -lt 200 || "${status}" -ge 300 ]]; then
    echo "request failed status=${status} url=${url}" >&2
    cat "${body}" >&2
    rm -f "${body}"
    return 1
  fi
  cat "${body}"
  rm -f "${body}"
}

api_post() {
  local url="$1"
  local json="$2"
  local body status
  body="$(mktemp)"
  status="$(curl -sS -o "${body}" -w '%{http_code}' \
    -H "Authorization: Bearer ${token}" \
    -H "Content-Type: application/json" \
    -H "Prefer: return=representation" \
    -d "${json}" \
    "${url}")"
  if [[ "${status}" -lt 200 || "${status}" -ge 300 ]]; then
    echo "request failed status=${status} url=${url}" >&2
    cat "${body}" >&2
    rm -f "${body}"
    return 1
  fi
  cat "${body}"
  rm -f "${body}"
}

api_get_error() {
  local url="$1"
  local want_status="$2"
  local body status
  body="$(mktemp)"
  status="$(curl -sS -o "${body}" -w '%{http_code}' -H "Authorization: Bearer ${token}" "${url}")"
  if [[ "${status}" != "${want_status}" ]]; then
    echo "request failed status=${status} want=${want_status} url=${url}" >&2
    cat "${body}" >&2
    rm -f "${body}"
    return 1
  fi
  cat "${body}"
  rm -f "${body}"
}

projects="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,name,tasks(id,title)&order=id.asc&tasks.order=id.asc")"
python3 - <<PY
import json
data=json.loads(${projects@Q})
assert data[0]["tasks"][0]["title"] == "design", data
PY

tasks="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title,projects(id,name),tags(id,name)&id=eq.10")"
python3 - <<PY
import json
data=json.loads(${tasks@Q})
assert data[0]["projects"]["name"] == "core", data
assert [t["name"] for t in data[0]["tags"]] == ["api"], data
PY

created="$(api_post \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title,projects(id,name)" \
  '{"id":12,"project_id":1,"title":"rest-created"}')"
python3 - <<PY
import json
data=json.loads(${created@Q})
assert data[0]["projects"]["name"] == "core", data
PY

computed="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,project_task_summary(id,title)&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${computed@Q})
assert [t["title"] for t in data[0]["project_task_summary"]] == ["design"], data
PY

rpc="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/search_tasks?term=build&select=id,title")"
python3 - <<PY
import json
data=json.loads(${rpc@Q})
assert data[0]["title"] == "build", data
PY

rpc_isolation="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/isolation_level")"
python3 - <<PY
import json
data=json.loads(${rpc_isolation@Q})
assert data == "serializable", data
PY

rpc_embed="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/search_tasks?term=build&select=id,title,projects(id,name)")"
python3 - <<PY
import json
data=json.loads(${rpc_embed@Q})
assert data[0]["projects"]["name"] == "core", data
PY

fts_tasks="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title&search_vector=fts(english).build&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${fts_tasks@Q})
assert data == [{"id": 11, "title": "build"}], data
PY

fts_embed="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks(id,title)&id=eq.1&tasks.search_vector=fts(english).build&tasks.order=id.asc")"
python3 - <<PY
import json
data=json.loads(${fts_embed@Q})
assert data == [{"id": 1, "tasks": [{"id": 11, "title": "build"}]}], data
PY

fts_rpc="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/search_tasks?term=&select=id,title&search_vector=fts(english).build")"
python3 - <<PY
import json
data=json.loads(${fts_rpc@Q})
assert data == [{"id": 11, "title": "build"}], data
PY

related_order="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,projects(name)&order=projects(name).asc,id.asc&limit=1")"
python3 - <<PY
import json
data=json.loads(${related_order@Q})
assert data == [{"id": 10, "projects": {"name": "core"}}], data
PY

csv_body="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: text/csv" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title&id=eq.10")"
CSV_BODY="${csv_body}" python3 - <<'PY'
import os
body=os.environ["CSV_BODY"]
assert body == "id,title\n10,design", body
PY

csv_insert="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: text/csv" \
  -H "Accept: text/csv" \
  -H "Prefer: return=representation" \
  --data-binary $'id,project_id,title\n13,1,csv-created\n' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title")"
CSV_INSERT="${csv_insert}" python3 - <<'PY'
import os
body=os.environ["CSV_INSERT"]
assert body == "id,title\n13,csv-created", body
PY

form_insert="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/x-www-form-urlencoded" \
  -H "Prefer: return=representation" \
  --data-binary 'id=90&project_id=1&title=form-created' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title")"
python3 - <<PY
import json
data=json.loads(${form_insert@Q})
assert data == [{"id": 90, "title": "form-created"}], data
PY

csv_null_insert="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: text/csv" \
  -H "Prefer: return=representation" \
  --data-binary $'id,project_id,title,details\n91,1,,NULL\n' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title,details")"
python3 - <<PY
import json
data=json.loads(${csv_null_insert@Q})
assert data == [{"id": 91, "title": "", "details": None}], data
PY

curl -fsS -X DELETE \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=in.(90,91)" >/dev/null

ignore_select_post_body="$(mktemp)"
ignore_select_post_status="$(curl -sS -X POST -o "${ignore_select_post_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"id":95,"project_id":1,"title":"ignore-select"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=missing(title)")"
[[ "${ignore_select_post_status}" == "201" ]]
[[ ! -s "${ignore_select_post_body}" ]]
rm -f "${ignore_select_post_body}"

ignore_select_patch_body="$(mktemp)"
ignore_select_patch_status="$(curl -sS -X PATCH -o "${ignore_select_patch_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: return=minimal" \
  --data-binary '{"details":"no-row"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.999&select=missing(title)")"
[[ "${ignore_select_patch_status}" == "204" ]]
[[ ! -s "${ignore_select_patch_body}" ]]
rm -f "${ignore_select_patch_body}"

ignore_select_delete_body="$(mktemp)"
ignore_select_delete_status="$(curl -sS -X DELETE -o "${ignore_select_delete_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: return=minimal" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.95&select=missing(title)")"
[[ "${ignore_select_delete_status}" == "204" ]]
[[ ! -s "${ignore_select_delete_body}" ]]
rm -f "${ignore_select_delete_body}"

post_range_headers="$(mktemp)"
post_range_body="$(mktemp)"
post_range_status="$(curl -sS -D "${post_range_headers}" -o "${post_range_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"id":93,"project_id":1,"title":"range-post"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks")"
[[ "${post_range_status}" == "201" ]]
grep -qi '^Content-Range: \*/\*' "${post_range_headers}"
rm -f "${post_range_headers}" "${post_range_body}"

post_count_range_headers="$(mktemp)"
post_count_range_body="$(mktemp)"
post_count_range_status="$(curl -sS -D "${post_count_range_headers}" -o "${post_count_range_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: return=representation, count=exact" \
  --data-binary '{"id":94,"project_id":1,"title":"range-post-count"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title")"
[[ "${post_count_range_status}" == "201" ]]
grep -qi '^Content-Range: \*/1' "${post_count_range_headers}"
python3 - <<PY
import json
data=json.load(open(${post_count_range_body@Q}))
assert data == [{"id": 94, "title": "range-post-count"}], data
PY
rm -f "${post_count_range_headers}" "${post_count_range_body}"

patch_empty_range_headers="$(mktemp)"
patch_empty_range_body="$(mktemp)"
patch_empty_range_status="$(curl -sS -X PATCH -D "${patch_empty_range_headers}" -o "${patch_empty_range_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: return=representation" \
  --data-binary '{"details":"no-row"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.999&select=id")"
[[ "${patch_empty_range_status}" == "200" ]]
grep -qi '^Content-Range: \*/\*' "${patch_empty_range_headers}"
python3 - <<PY
import json
data=json.load(open(${patch_empty_range_body@Q}))
assert data == [], data
PY
rm -f "${patch_empty_range_headers}" "${patch_empty_range_body}"

delete_range_headers="$(mktemp)"
delete_range_body="$(mktemp)"
delete_range_status="$(curl -sS -X DELETE -D "${delete_range_headers}" -o "${delete_range_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.93")"
[[ "${delete_range_status}" == "204" ]]
grep -qi '^Content-Range: \*/\*' "${delete_range_headers}"
rm -f "${delete_range_headers}" "${delete_range_body}"

delete_count_range_headers="$(mktemp)"
delete_count_range_body="$(mktemp)"
delete_count_range_status="$(curl -sS -X DELETE -D "${delete_count_range_headers}" -o "${delete_count_range_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: return=representation, count=exact" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.94&select=id,title")"
[[ "${delete_count_range_status}" == "200" ]]
grep -qi '^Content-Range: \*/1' "${delete_count_range_headers}"
python3 - <<PY
import json
data=json.load(open(${delete_count_range_body@Q}))
assert data == [{"id": 94, "title": "range-post-count"}], data
PY
rm -f "${delete_count_range_headers}" "${delete_count_range_body}"

duplicate_key_headers="$(mktemp)"
duplicate_key_body="$(mktemp)"
duplicate_key_status="$(curl -sS -D "${duplicate_key_headers}" -o "${duplicate_key_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"id":10,"project_id":1,"title":"duplicate"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks")"
[[ "${duplicate_key_status}" == "409" ]]
grep -qi '^Proxy-Status: PostgREST; error=23505' "${duplicate_key_headers}"
python3 - <<PY
import json
data=json.load(open(${duplicate_key_body@Q}))
assert data["code"] == "23505", data
assert "duplicate key value" in data["message"], data
assert data["details"], data
PY
rm -f "${duplicate_key_headers}" "${duplicate_key_body}"

foreign_key_headers="$(mktemp)"
foreign_key_body="$(mktemp)"
foreign_key_status="$(curl -sS -D "${foreign_key_headers}" -o "${foreign_key_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"id":92,"project_id":999,"title":"bad-fk"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks")"
[[ "${foreign_key_status}" == "409" ]]
grep -qi '^Proxy-Status: PostgREST; error=23503' "${foreign_key_headers}"
python3 - <<PY
import json
data=json.load(open(${foreign_key_body@Q}))
assert data["code"] == "23503", data
assert "foreign key constraint" in data["message"], data
assert data["details"], data
PY
rm -f "${foreign_key_headers}" "${foreign_key_body}"

private_notes="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/private_notes?select=id")"
python3 - <<PY
import json
data=json.loads(${private_notes@Q})
assert data == [{"id": 1}], data
PY

anon_private_headers="$(mktemp)"
anon_private_body="$(mktemp)"
anon_private_status="$(curl -sS -D "${anon_private_headers}" -o "${anon_private_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${anon_token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/private_notes?select=id")"
[[ "${anon_private_status}" == "401" ]]
grep -qi '^Proxy-Status: PostgREST; error=42501' "${anon_private_headers}"
python3 - <<PY
import json
data=json.load(open(${anon_private_body@Q}))
assert data["code"] == "42501", data
assert "permission denied" in data["message"], data
PY
rm -f "${anon_private_headers}" "${anon_private_body}"

bad_payload_body="$(mktemp)"
bad_payload_status="$(curl -sS -o "${bad_payload_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '}{ x = 2' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks")"
[[ "${bad_payload_status}" == "400" ]]
python3 - <<PY
import json
data=json.load(open(${bad_payload_body@Q}))
assert data["code"] == "PGRST102" and data["message"] == "Empty or invalid json", data
PY
rm -f "${bad_payload_body}"

bad_type_body="$(mktemp)"
bad_type_status="$(curl -sS -o "${bad_type_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: text/plain" \
  --data-binary '{"id":19,"project_id":1,"title":"bad"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks")"
[[ "${bad_type_status}" == "400" ]]
python3 - <<PY
import json
data=json.load(open(${bad_type_body@Q}))
assert data["code"] == "PGRST102" and data["message"] == "Content-Type not acceptable: text/plain", data
PY
rm -f "${bad_type_body}"

bad_uniform_body="$(mktemp)"
bad_uniform_status="$(curl -sS -o "${bad_uniform_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '[{"id":19,"project_id":1,"title":"a"},{"id":20,"project_id":1,"title":"b","details":"extra"}]' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks")"
[[ "${bad_uniform_status}" == "400" ]]
python3 - <<PY
import json
data=json.load(open(${bad_uniform_body@Q}))
assert data["code"] == "PGRST102" and data["message"] == "All object keys must match", data
PY
rm -f "${bad_uniform_body}"

bad_csv_body="$(mktemp)"
bad_csv_status="$(curl -sS -o "${bad_csv_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: text/csv" \
  --data-binary $'id,project_id,title\n19,1,bad\n20,1\n' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks")"
[[ "${bad_csv_status}" == "400" ]]
python3 - <<PY
import json
data=json.load(open(${bad_csv_body@Q}))
assert data["code"] == "PGRST102" and data["message"] == "All lines must have same number of fields", data
PY
rm -f "${bad_csv_body}"

plain_body="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: text/plain" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.10")"
python3 - <<PY
body=${plain_body@Q}
assert body == "10:design", body
PY

plain_rpc="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: text/plain" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/welcome_plain")"
python3 - <<PY
body=${plain_rpc@Q}
assert body == "welcome-media", body
PY

raw_json_rpc="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"A":1,"B":{"C":2}}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/echo_raw_json")"
python3 - <<PY
import json
data=json.loads(${raw_json_rpc@Q})
assert data == {"A": 1, "B": {"C": 2}}, data
PY

raw_plain_rpc="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: text/plain" \
  -H "Accept: text/plain" \
  --data-binary 'raw unnamed text' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/echo_raw_plain")"
python3 - <<PY
body=${raw_plain_rpc@Q}
assert body == "raw unnamed text", body
PY

raw_xml_rpc="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: text/xml" \
  -H "Accept: text/xml" \
  --data-binary '<note><body>raw xml</body></note>' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/echo_raw_xml")"
python3 - <<PY
body=${raw_xml_rpc@Q}
assert body == "<note><body>raw xml</body></note>", body
PY

raw_bytes_in="$(mktemp)"
raw_bytes_out="$(mktemp)"
printf '\000\001\002\377raw-bytes' >"${raw_bytes_in}"
curl -fsS -X POST -o "${raw_bytes_out}" \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/octet-stream" \
  -H "Accept: application/octet-stream" \
  --data-binary @"${raw_bytes_in}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/echo_raw_bytes"
cmp "${raw_bytes_in}" "${raw_bytes_out}"
rm -f "${raw_bytes_in}" "${raw_bytes_out}"

repeated_rpc="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/sayhello?name=ignored&name=world")"
python3 - <<PY
import json
data=json.loads(${repeated_rpc@Q})
assert data == "Hello, world", data
PY

repeated_nonvariadic_with_variadic_rpc="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/sayhello_variadic?name=ignored&name=world&v=unused")"
python3 - <<PY
import json
data=json.loads(${repeated_nonvariadic_with_variadic_rpc@Q})
assert data == "Hello, world", data
PY

variadic_get_rpc="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/variadic_param?v=hi&v=there")"
python3 - <<PY
import json
data=json.loads(${variadic_get_rpc@Q})
assert data == ["hi", "there"], data
PY

variadic_form_rpc="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/x-www-form-urlencoded" \
  --data-binary 'v=from&v=form' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/variadic_param")"
python3 - <<PY
import json
data=json.loads(${variadic_form_rpc@Q})
assert data == ["from", "form"], data
PY

variadic_json_rpc="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"v":["json","array"]}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/variadic_param")"
python3 - <<PY
import json
data=json.loads(${variadic_json_rpc@Q})
assert data == ["json", "array"], data
PY

overloaded_noarg="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/overloaded_raw_rpc")"
python3 - <<PY
import json
data=json.loads(${overloaded_noarg@Q})
assert data == 1, data
PY

overloaded_named="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"x":1,"y":2}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/overloaded_raw_rpc")"
python3 - <<PY
import json
data=json.loads(${overloaded_named@Q})
assert data == 3, data
PY

overloaded_raw="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"A":1}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/overloaded_raw_rpc")"
python3 - <<PY
import json
data=json.loads(${overloaded_raw@Q})
assert data == {"A": 1}, data
PY

default_noarg="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/overloaded_default_rpc")"
python3 - <<PY
import json
data=json.loads(${default_noarg@Q})
assert data == "fallback", data
PY

default_named="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"must_param":1}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/overloaded_default_rpc")"
python3 - <<PY
import json
data=json.loads(${default_named@Q})
assert data == 1, data
PY

default_required_plus_optional="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"a":4}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/overloaded_default_rpc")"
python3 - <<PY
import json
data=json.loads(${default_required_plus_optional@Q})
assert data == "4:tail", data
PY

default_all_required="$(curl -fsS -X POST \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{"a":2,"must_param":4}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/overloaded_default_rpc")"
python3 - <<PY
import json
data=json.loads(${default_all_required@Q})
assert data == 6, data
PY

guc_headers="$(mktemp)"
guc_body="$(mktemp)"
guc_status="$(curl -sS -X POST -D "${guc_headers}" -o "${guc_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/guc_response")"
[[ "${guc_status}" == "202" ]]
grep -qi '^X-Guc-Test: one' "${guc_headers}"
grep -qi '^X-Guc-Test: two' "${guc_headers}"
grep -qi '^Content-Type: application/custom+json' "${guc_headers}"
python3 - <<PY
import json
data=json.load(open(${guc_body@Q}))
assert data == {"ok": True}, data
PY
rm -f "${guc_headers}" "${guc_body}"

bad_guc_headers_body="$(mktemp)"
bad_guc_headers_headers="$(mktemp)"
bad_guc_headers_status="$(curl -sS -X POST -D "${bad_guc_headers_headers}" -o "${bad_guc_headers_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/bad_guc_headers")"
[[ "${bad_guc_headers_status}" == "500" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST111' "${bad_guc_headers_headers}"
python3 - <<PY
import json
data=json.load(open(${bad_guc_headers_body@Q}))
assert data["code"] == "PGRST111", data
assert data["message"] == "response.headers guc must be a JSON array composed of objects with a single key and a string value", data
PY
rm -f "${bad_guc_headers_headers}" "${bad_guc_headers_body}"

bad_guc_status_body="$(mktemp)"
bad_guc_status_headers="$(mktemp)"
bad_guc_status_status="$(curl -sS -X POST -D "${bad_guc_status_headers}" -o "${bad_guc_status_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/bad_guc_status")"
[[ "${bad_guc_status_status}" == "500" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST112' "${bad_guc_status_headers}"
python3 - <<PY
import json
data=json.load(open(${bad_guc_status_body@Q}))
assert data["code"] == "PGRST112", data
assert data["message"] == "response.status guc must be a valid status code", data
PY
rm -f "${bad_guc_status_headers}" "${bad_guc_status_body}"

pt_raise_headers="$(mktemp)"
pt_raise_body="$(mktemp)"
pt_raise_status="$(curl -sS -X POST -D "${pt_raise_headers}" -o "${pt_raise_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/raise_pt402")"
[[ "${pt_raise_status}" == "402" ]]
grep -qi '^Proxy-Status: PostgREST; error=PT402' "${pt_raise_headers}"
python3 - <<PY
import json
data=json.load(open(${pt_raise_body@Q}))
assert data == {"code": "PT402", "message": "Payment Required", "details": "Quota exceeded", "hint": "Upgrade your plan"}, data
PY
rm -f "${pt_raise_headers}" "${pt_raise_body}"

pgrst_raise_headers="$(mktemp)"
pgrst_raise_body="$(mktemp)"
pgrst_raise_status="$(curl -sS -X POST -D "${pgrst_raise_headers}" -o "${pgrst_raise_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/raise_pgrst")"
[[ "${pgrst_raise_status}" == "332" ]]
grep -qi '^Proxy-Status: PostgREST; error=123' "${pgrst_raise_headers}"
grep -qi '^X-Header: str' "${pgrst_raise_headers}"
python3 - <<PY
import json
data=json.load(open(${pgrst_raise_body@Q}))
assert data == {"code": "123", "message": "ABC", "details": "DEF", "hint": "XYZ"}, data
PY
rm -f "${pgrst_raise_headers}" "${pgrst_raise_body}"

bad_pgrst_raise_headers="$(mktemp)"
bad_pgrst_raise_body="$(mktemp)"
bad_pgrst_raise_status="$(curl -sS -X POST -D "${bad_pgrst_raise_headers}" -o "${bad_pgrst_raise_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  --data-binary '{}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/raise_bad_pgrst")"
[[ "${bad_pgrst_raise_status}" == "500" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST121' "${bad_pgrst_raise_headers}"
python3 - <<PY
import json
data=json.load(open(${bad_pgrst_raise_body@Q}))
assert data["code"] == "PGRST121", data
assert data["message"] == "Could not parse JSON in the \\"RAISE SQLSTATE 'PGRST'\\" error", data
assert data["details"] == "Invalid JSON value for MESSAGE: 'INVALID'", data
PY
rm -f "${bad_pgrst_raise_headers}" "${bad_pgrst_raise_body}"

plain_rpc_set="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: text/plain" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/search_tasks?term=build")"
python3 - <<PY
body=${plain_rpc_set@Q}
assert body == "11:build", body
PY

plain_insert="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Accept: text/plain" \
  -H "Prefer: return=representation" \
  -d '{"id":14,"project_id":1,"title":"custom-write"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks")"
python3 - <<PY
body=${plain_insert@Q}
assert body == "14:custom-write", body
PY

singular="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: application/vnd.pgrst.object+json" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title&id=eq.10")"
python3 - <<PY
import json
data=json.loads(${singular@Q})
assert data == {"id": 10, "title": "design"}, data
PY

stripped="$(curl -fsS \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: application/vnd.pgrst.array+json;nulls=stripped" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,details&id=eq.10")"
python3 - <<PY
import json
data=json.loads(${stripped@Q})
assert data == [{"id": 10}], data
PY

json_path="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,metadata-%3E%3Estatus&metadata-%3E%3Estatus=eq.open&order=metadata-%3E%3Erank.desc")"
python3 - <<PY
import json
data=json.loads(${json_path@Q})
assert data == [{"id": 10, "status": "open"}], data
PY

quantified="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title&id=eq(any).%7B10,11%7D&title=ilike(any).%7B*des*,*zzz*%7D")"
python3 - <<PY
import json
data=json.loads(${quantified@Q})
assert data == [{"id": 10, "title": "design"}], data
PY

distinct_rows="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id&details=isdistinct.ship%20it&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${distinct_rows@Q})
ids=[row["id"] for row in data]
assert 10 in ids and 11 not in ids, data
PY

nested_logic="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks(id,title,tags(id,name))&tasks.or=(metadata-%3E%3Estatus.eq.open,title.eq.build)&tasks.tags.not.or=(name.eq.archived,name.eq.internal)&tasks.order=id.asc&tasks.tags.order=name.desc")"
python3 - <<PY
import json
data=json.loads(${nested_logic@Q})
titles=[task["title"] for task in data[0]["tasks"]]
assert titles == ["design"], data
assert data[0]["tasks"][0]["tags"], data
PY

embedded_inner="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks!inner(id)&tasks.id=eq.10&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${embedded_inner@Q})
assert data == [{"id": 1, "tasks": [{"id": 10}]}], data
PY

embedded_inner_none="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks!inner(id)&tasks.id=eq.999&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${embedded_inner_none@Q})
assert data == [], data
PY

embedded_null="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks(id)&tasks=is.null&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${embedded_null@Q})
assert data == [{"id": 2, "tasks": []}], data
PY

empty_embed_null="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks()&tasks=is.null&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${empty_embed_null@Q})
assert data == [{"id": 2}], data
PY

embedded_not_null="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks(id)&tasks=not.is.null&order=id.asc&tasks.order=id.asc")"
python3 - <<PY
import json
data=json.loads(${embedded_not_null@Q})
assert data == [{"id": 1, "tasks": [{"id": 10}]}], data
PY

empty_embed_inner="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks!inner()&tasks.id=eq.10&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${empty_embed_inner@Q})
assert data == [{"id": 1}], data
PY

count_headers="$(mktemp)"
curl -fsS -D "${count_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: count=exact" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks(id)&tasks=not.is.null&order=id.asc"
grep -qi '^Content-Range: 0-0/1' "${count_headers}"
rm -f "${count_headers}"

count_none_headers="$(mktemp)"
curl -fsS -D "${count_none_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: handling=strict, count=none" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks(id)&tasks=not.is.null&order=id.asc"
grep -qi '^Content-Range: 0-0/\*' "${count_none_headers}"
grep -qi '^Preference-Applied: handling=strict' "${count_none_headers}"
if grep -qi 'count=none' "${count_none_headers}"; then
  echo "count=none should not be echoed in Preference-Applied" >&2
  cat "${count_none_headers}" >&2
  exit 1
fi
rm -f "${count_none_headers}"

APP_PORT="${APP_PORT}" PROJECT_REF="${PROJECT_REF}" TOKEN="${token}" python3 - <<'PY'
import http.client
import os

conn = http.client.HTTPConnection("127.0.0.1", int(os.environ["APP_PORT"]), timeout=10)
path = f"/p/{os.environ['PROJECT_REF']}/rest/v1/projects?select=id&order=id.asc"
conn.request("HEAD", path, headers={
    "Authorization": f"Bearer {os.environ['TOKEN']}",
    "Prefer": "count=exact",
})
resp = conn.getresponse()
body = resp.read()
headers = {key.lower(): value for key, value in resp.getheaders()}
assert resp.status == 206, (resp.status, headers, body)
assert headers.get("content-range") == "0-0/2", (headers, body)
assert body == b"", body
conn.close()
PY

planned_projects_total="$(
  "${psql_tenant[@]}" -tA <<'SQL' | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["Plan"]["Plan Rows"])'
explain (format json) select 1 from projects where id = 1 and name = 'core';
SQL
)"
planned_count_headers="$(mktemp)"
curl -fsS -D "${planned_count_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: count=planned" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&name=eq.core&id=eq.1&limit=1"
grep -qi "^Content-Range: 0-0/${planned_projects_total}" "${planned_count_headers}"
grep -qi '^Preference-Applied: count=planned' "${planned_count_headers}"
rm -f "${planned_count_headers}"

estimated_small_headers="$(mktemp)"
curl -fsS -D "${estimated_small_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: count=estimated" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&id=eq.2&limit=1"
grep -qi '^Content-Range: 0-0/1' "${estimated_small_headers}"
grep -qi '^Preference-Applied: count=estimated' "${estimated_small_headers}"
rm -f "${estimated_small_headers}"

exact_core_tasks="$("${psql_tenant[@]}" -tA -c "select count(*) from tasks where project_id = 1")"
planned_core_tasks="$(
  "${psql_tenant[@]}" -tA <<'SQL' | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["Plan"]["Plan Rows"])'
explain (format json) select 1 from tasks where project_id = 1;
SQL
)"
estimated_core_tasks="$(python3 - <<PY
exact = int(${exact_core_tasks@Q})
planned = int(${planned_core_tasks@Q})
db_max_rows = 1
limited_exact = min(exact, db_max_rows + 1)
print(max(limited_exact, planned))
PY
)"
estimated_large_headers="$(mktemp)"
curl -fsS -D "${estimated_large_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: count=estimated" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id&project_id=eq.1&limit=1"
grep -qi "^Content-Range: 0-0/${estimated_core_tasks}" "${estimated_large_headers}"
rm -f "${estimated_large_headers}"

vary_headers="$(mktemp)"
curl -fsS -D "${vary_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&limit=1"
grep -qi '^Vary: Accept, Prefer, Range' "${vary_headers}"
rm -f "${vary_headers}"

content_location_headers="$(mktemp)"
curl -fsS -D "${content_location_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?name=eq.core&id=eq.1&select=id"
grep -qi '^Content-Location: /projects?id=eq.1&name=eq.core&select=id' "${content_location_headers}"
rm -f "${content_location_headers}"

rpc_content_location_headers="$(mktemp)"
curl -fsS -D "${rpc_content_location_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/search_tasks?term=build&select=id"
if grep -qi '^Content-Location:' "${rpc_content_location_headers}"; then
  echo "rpc read should not include Content-Location" >&2
  exit 1
fi
rm -f "${rpc_content_location_headers}"

cors_vary_headers="$(mktemp)"
curl -fsS -D "${cors_vary_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  -H "Origin: https://example.com" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&limit=1"
grep -qi '^Access-Control-Allow-Origin: \*' "${cors_vary_headers}"
grep -qi '^Access-Control-Allow-Methods: GET, POST, PATCH, PUT, DELETE, OPTIONS, HEAD' "${cors_vary_headers}"
grep -qi '^Access-Control-Max-Age: 86400' "${cors_vary_headers}"
grep -qi '^Vary: Origin, Accept, Prefer, Range' "${cors_vary_headers}"
grep -qi '^Content-Location: /projects?limit=1&select=id' "${cors_vary_headers}"
grep -qi '^Access-Control-Expose-Headers: .*Content-Location' "${cors_vary_headers}"
rm -f "${cors_vary_headers}"

options_relation_headers="$(mktemp)"
options_relation_status="$(curl -sS -X OPTIONS -D "${options_relation_headers}" -o /dev/null -w '%{http_code}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects")"
[[ "${options_relation_status}" == "200" ]]
grep -qi '^Allow: OPTIONS,GET,HEAD,POST,PUT,PATCH,DELETE' "${options_relation_headers}"
grep -qi '^Content-Length: 0' "${options_relation_headers}"
rm -f "${options_relation_headers}"

options_rpc_stable_headers="$(mktemp)"
options_rpc_stable_status="$(curl -sS -X OPTIONS -D "${options_rpc_stable_headers}" -o /dev/null -w '%{http_code}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/search_tasks")"
[[ "${options_rpc_stable_status}" == "200" ]]
grep -qi '^Allow: OPTIONS,GET,HEAD,POST' "${options_rpc_stable_headers}"
rm -f "${options_rpc_stable_headers}"

options_rpc_volatile_headers="$(mktemp)"
options_rpc_volatile_status="$(curl -sS -X OPTIONS -D "${options_rpc_volatile_headers}" -o /dev/null -w '%{http_code}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/reset_tasks")"
[[ "${options_rpc_volatile_status}" == "200" ]]
grep -qi '^Allow: OPTIONS,POST' "${options_rpc_volatile_headers}"
rm -f "${options_rpc_volatile_headers}"

options_root_headers="$(mktemp)"
options_root_status="$(curl -sS -X OPTIONS -D "${options_root_headers}" -o /dev/null -w '%{http_code}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/")"
[[ "${options_root_status}" == "200" ]]
grep -qi '^Allow: OPTIONS,GET,HEAD' "${options_root_headers}"
rm -f "${options_root_headers}"

options_missing_body="$(mktemp)"
options_missing_status="$(curl -sS -X OPTIONS -o "${options_missing_body}" -w '%{http_code}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/missing")"
[[ "${options_missing_status}" == "404" ]]
python3 - <<PY
import json
data=json.load(open(${options_missing_body@Q}))
assert data["code"] == "PGRST205", data
PY
rm -f "${options_missing_body}"

empty_range_headers="$(mktemp)"
empty_range_body="$(mktemp)"
empty_range_status="$(curl -sS -D "${empty_range_headers}" -o "${empty_range_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&id=eq.999")"
[[ "${empty_range_status}" == "200" ]]
grep -qi '^Content-Range: \*/\*' "${empty_range_headers}"
python3 - <<PY
import json
data=json.load(open(${empty_range_body@Q}))
assert data == [], data
PY
rm -f "${empty_range_headers}" "${empty_range_body}"

empty_count_headers="$(mktemp)"
empty_count_body="$(mktemp)"
empty_count_status="$(curl -sS -D "${empty_count_headers}" -o "${empty_count_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: count=exact" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&id=eq.999")"
[[ "${empty_count_status}" == "200" ]]
grep -qi '^Content-Range: \*/0' "${empty_count_headers}"
python3 - <<PY
import json
data=json.load(open(${empty_count_body@Q}))
assert data == [], data
PY
rm -f "${empty_count_headers}" "${empty_count_body}"

header_range_headers="$(mktemp)"
header_range_body="$(mktemp)"
header_range_status="$(curl -sS -D "${header_range_headers}" -o "${header_range_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Range: items=0-0" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&order=id.asc&limit=2")"
[[ "${header_range_status}" == "200" ]]
grep -qi '^Content-Range: 0-0/\*' "${header_range_headers}"
python3 - <<PY
import json
data=json.load(open(${header_range_body@Q}))
assert data == [{"id": 1}], data
PY
rm -f "${header_range_headers}" "${header_range_body}"

standard_range_headers="$(mktemp)"
standard_range_body="$(mktemp)"
standard_range_status="$(curl -sS -D "${standard_range_headers}" -o "${standard_range_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Range-Unit: items" \
  -H "Range: 0-0" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&order=id.asc&limit=2")"
[[ "${standard_range_status}" == "200" ]]
grep -qi '^Content-Range: 0-0/\*' "${standard_range_headers}"
python3 - <<PY
import json
data=json.load(open(${standard_range_body@Q}))
assert data == [{"id": 1}], data
PY
rm -f "${standard_range_headers}" "${standard_range_body}"

range_error_headers="$(mktemp)"
range_error_body="$(mktemp)"
range_error_status="$(curl -sS -D "${range_error_headers}" -o "${range_error_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: count=exact" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&offset=100")"
[[ "${range_error_status}" == "416" ]]
grep -qi '^Content-Range: \*/2' "${range_error_headers}"
python3 - <<PY
import json
data=json.load(open(${range_error_body@Q}))
assert data["code"] == "PGRST103", data
assert data["message"] == "Requested range not satisfiable", data
assert data["details"] == "An offset of 100 was requested, but there are only 2 rows.", data
PY
rm -f "${range_error_headers}" "${range_error_body}"

unknown_filter_headers="$(mktemp)"
unknown_filter_body="$(mktemp)"
unknown_filter_status="$(curl -sS -D "${unknown_filter_headers}" -o "${unknown_filter_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&id=noop.1")"
[[ "${unknown_filter_status}" == "400" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST100' "${unknown_filter_headers}"
if grep -qi '^X-Supabase-Rest-Requires-Dedicated:' "${unknown_filter_headers}"; then
  echo "unknown filter should not require dedicated PostgREST" >&2
  exit 1
fi
python3 - <<PY
import json
data=json.load(open(${unknown_filter_body@Q}))
assert data["code"] == "PGRST100", data
PY
rm -f "${unknown_filter_headers}" "${unknown_filter_body}"

not_embedded_headers="$(mktemp)"
not_embedded_body="$(mktemp)"
not_embedded_status="$(curl -sS -D "${not_embedded_headers}" -o "${not_embedded_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&tasks.id=eq.10")"
[[ "${not_embedded_status}" == "400" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST108' "${not_embedded_headers}"
if grep -qi '^X-Supabase-Rest-Requires-Dedicated:' "${not_embedded_headers}"; then
  echo "missing embedded resource should not require dedicated PostgREST" >&2
  exit 1
fi
python3 - <<PY
import json
data=json.load(open(${not_embedded_body@Q}))
assert data["code"] == "PGRST108", data
assert data["message"] == "'tasks' is not an embedded resource in this request", data
assert data["hint"] == "Verify that 'tasks' is included in the 'select' query parameter.", data
PY
rm -f "${not_embedded_headers}" "${not_embedded_body}"

related_order_to_many_body="$(mktemp)"
related_order_to_many_status="$(curl -sS -o "${related_order_to_many_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks(id)&order=tasks(id)")"
[[ "${related_order_to_many_status}" == "400" ]]
python3 - <<PY
import json
data=json.load(open(${related_order_to_many_body@Q}))
assert data["code"] == "PGRST118", data
assert data["message"] == "A related order on 'tasks' is not possible", data
assert data["details"] == "'projects' and 'tasks' do not form a many-to-one or one-to-one relationship", data
PY
rm -f "${related_order_to_many_body}"

invalid_pref_headers="$(mktemp)"
invalid_pref_body="$(mktemp)"
invalid_pref_status="$(curl -sS -D "${invalid_pref_headers}" -o "${invalid_pref_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: anything, handling=strict" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id")"
[[ "${invalid_pref_status}" == "400" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST122' "${invalid_pref_headers}"
python3 - <<PY
import json
data=json.load(open(${invalid_pref_body@Q}))
assert data["code"] == "PGRST122", data
assert data["message"] == "Invalid preferences given with handling=strict", data
assert data["details"] == "Invalid preferences: anything", data
PY
rm -f "${invalid_pref_headers}" "${invalid_pref_body}"

invalid_max_pref_headers="$(mktemp)"
invalid_max_pref_body="$(mktemp)"
invalid_max_pref_status="$(curl -sS -D "${invalid_max_pref_headers}" -o "${invalid_max_pref_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: handling=strict, max-affected=abc" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id")"
[[ "${invalid_max_pref_status}" == "400" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST122' "${invalid_max_pref_headers}"
python3 - <<PY
import json
data=json.load(open(${invalid_max_pref_body@Q}))
assert data["code"] == "PGRST122", data
assert data["message"] == "Invalid preferences given with handling=strict", data
assert data["details"] == "Invalid preferences: max-affected=abc", data
PY
rm -f "${invalid_max_pref_headers}" "${invalid_max_pref_body}"

rpc_max_pref_headers="$(mktemp)"
rpc_max_pref_body="$(mktemp)"
rpc_max_pref_status="$(curl -sS -X POST -D "${rpc_max_pref_headers}" -o "${rpc_max_pref_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: handling=strict, max-affected=1" \
  --data-binary '{"term":""}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/search_tasks")"
[[ "${rpc_max_pref_status}" == "400" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST124' "${rpc_max_pref_headers}"
python3 - <<PY
import json
data=json.load(open(${rpc_max_pref_body@Q}))
assert data["code"] == "PGRST124", data
assert data["message"] == "Query result exceeds max-affected preference constraint", data
assert str(data["details"]).startswith("The query affects "), data
PY
rm -f "${rpc_max_pref_headers}" "${rpc_max_pref_body}"

rpc_max_void_headers="$(mktemp)"
rpc_max_void_body="$(mktemp)"
rpc_max_void_status="$(curl -sS -X POST -D "${rpc_max_void_headers}" -o "${rpc_max_void_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: handling=strict, max-affected=20" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/rpc/reset_tasks")"
[[ "${rpc_max_void_status}" == "400" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST128' "${rpc_max_void_headers}"
python3 - <<PY
import json
data=json.load(open(${rpc_max_void_body@Q}))
assert data["code"] == "PGRST128", data
assert data["message"] == "Function must return SETOF or TABLE when max-affected preference is used with handling=strict", data
PY
rm -f "${rpc_max_void_headers}" "${rpc_max_void_body}"

read_pref_filter_headers="$(mktemp)"
curl -fsS -D "${read_pref_filter_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: resolution=merge-duplicates, missing=default, return=representation, count=exact, handling=strict, max-affected=10" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&limit=1"
grep -qi '^Preference-Applied: count=exact, handling=strict' "${read_pref_filter_headers}"
if grep -Eqi 'return=representation|resolution=merge-duplicates|missing=default|max-affected=10' "${read_pref_filter_headers}"; then
  echo "read Preference-Applied leaked mutation-only preferences" >&2
  cat "${read_pref_filter_headers}" >&2
  exit 1
fi
rm -f "${read_pref_filter_headers}"

patch_pref_filter_headers="$(mktemp)"
patch_pref_filter_status="$(curl -sS -X PATCH -D "${patch_pref_filter_headers}" -o /dev/null -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: resolution=merge-duplicates, missing=default, return=representation, handling=strict, max-affected=10" \
  -d '{"details":"no-row"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.999&columns=details&select=id")"
[[ "${patch_pref_filter_status}" == "200" ]]
grep -qi '^Preference-Applied: missing=default, return=representation, handling=strict, max-affected=10' "${patch_pref_filter_headers}"
if grep -qi 'resolution=merge-duplicates' "${patch_pref_filter_headers}"; then
  echo "patch Preference-Applied leaked insert-only resolution preference" >&2
  cat "${patch_pref_filter_headers}" >&2
  exit 1
fi
rm -f "${patch_pref_filter_headers}"

delete_pref_filter_headers="$(mktemp)"
delete_pref_filter_status="$(curl -sS -X DELETE -D "${delete_pref_filter_headers}" -o /dev/null -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: resolution=merge-duplicates, missing=default, return=representation, count=exact, handling=strict, max-affected=10" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.999&select=id")"
[[ "${delete_pref_filter_status}" == "200" ]]
grep -qi '^Preference-Applied: return=representation, count=exact, handling=strict, max-affected=10' "${delete_pref_filter_headers}"
if grep -Eqi 'resolution=merge-duplicates|missing=default' "${delete_pref_filter_headers}"; then
  echo "delete Preference-Applied leaked non-delete preferences" >&2
  cat "${delete_pref_filter_headers}" >&2
  exit 1
fi
rm -f "${delete_pref_filter_headers}"

timezone_headers="$(mktemp)"
timezone_body="$(mktemp)"
timezone_status="$(curl -sS -D "${timezone_headers}" -o "${timezone_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: timezone=America/Los_Angeles" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/timestamps?select=t&order=id.asc")"
[[ "${timezone_status}" == "200" ]]
grep -qi '^Preference-Applied: timezone=America/Los_Angeles' "${timezone_headers}"
python3 - <<PY
import json
data=json.load(open(${timezone_body@Q}))
assert data == [
  {"t": "2023-10-18T05:37:59.611-07:00"},
], data
PY
rm -f "${timezone_headers}" "${timezone_body}"

invalid_timezone_headers="$(mktemp)"
invalid_timezone_body="$(mktemp)"
invalid_timezone_status="$(curl -sS -D "${invalid_timezone_headers}" -o "${invalid_timezone_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: handling=strict, timezone=Invalid/Timezone" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/timestamps?select=t")"
[[ "${invalid_timezone_status}" == "400" ]]
grep -qi '^Proxy-Status: PostgREST; error=PGRST122' "${invalid_timezone_headers}"
python3 - <<PY
import json
data=json.load(open(${invalid_timezone_body@Q}))
assert data["code"] == "PGRST122", data
assert data["message"] == "Invalid preferences given with handling=strict", data
assert data["details"] == "Invalid preferences: timezone=Invalid/Timezone", data
PY
rm -f "${invalid_timezone_headers}" "${invalid_timezone_body}"

missing_default_headers="$(mktemp)"
missing_default_body="$(mktemp)"
missing_default_status="$(curl -sS -X PATCH -D "${missing_default_headers}" -o "${missing_default_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: missing=default, return=representation" \
  -d '{"details":"missing-default"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.10&columns=details,priority&select=id,details,priority")"
[[ "${missing_default_status}" == "200" ]]
grep -qi '^Preference-Applied: missing=default, return=representation' "${missing_default_headers}"
python3 - <<PY
import json
data=json.load(open(${missing_default_body@Q}))
assert data == [{"id": 10, "details": "missing-default", "priority": 7}], data
PY
rm -f "${missing_default_headers}" "${missing_default_body}"

tx_pref_headers="$(mktemp)"
tx_pref_body="$(mktemp)"
tx_pref_status="$(curl -sS -D "${tx_pref_headers}" -o "${tx_pref_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Prefer: handling=strict, tx=rollback" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id&limit=1")"
[[ "${tx_pref_status}" == "200" ]]
grep -qi '^Preference-Applied: tx=rollback, handling=strict' "${tx_pref_headers}"
python3 - <<PY
import json
data=json.load(open(${tx_pref_body@Q}))
assert data == [{"id": 1}], data
PY
rm -f "${tx_pref_headers}" "${tx_pref_body}"

tx_rollback_headers="$(mktemp)"
tx_rollback_body="$(mktemp)"
tx_rollback_status="$(curl -sS -X POST -D "${tx_rollback_headers}" -o "${tx_rollback_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: tx=rollback" \
  -H "Prefer: return=representation" \
  -d '{"id":17,"project_id":1,"title":"tx-rollback"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title")"
[[ "${tx_rollback_status}" == "201" ]]
grep -qi '^Preference-Applied: return=representation, tx=rollback' "${tx_rollback_headers}"
python3 - <<PY
import json
data=json.load(open(${tx_rollback_body@Q}))
assert data == [{"id": 17, "title": "tx-rollback"}], data
PY
rm -f "${tx_rollback_headers}" "${tx_rollback_body}"

tx_rollback_check="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title&id=eq.17")"
python3 - <<PY
import json
data=json.loads(${tx_rollback_check@Q})
assert data == [], data
PY

tx_commit_headers="$(mktemp)"
tx_commit_body="$(mktemp)"
tx_commit_status="$(curl -sS -X POST -D "${tx_commit_headers}" -o "${tx_commit_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: tx=commit" \
  -H "Prefer: return=representation" \
  -d '{"id":17,"project_id":1,"title":"tx-commit"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title")"
[[ "${tx_commit_status}" == "201" ]]
grep -qi '^Preference-Applied: return=representation, tx=commit' "${tx_commit_headers}"
python3 - <<PY
import json
data=json.load(open(${tx_commit_body@Q}))
assert data == [{"id": 17, "title": "tx-commit"}], data
PY
rm -f "${tx_commit_headers}" "${tx_commit_body}"

tx_commit_check="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title&id=eq.17")"
python3 - <<PY
import json
data=json.loads(${tx_commit_check@Q})
assert data == [{"id": 17, "title": "tx-commit"}], data
PY

lenient_max_headers="$(mktemp)"
lenient_max_body="$(mktemp)"
lenient_max_status="$(curl -sS -X PATCH -D "${lenient_max_headers}" -o "${lenient_max_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: handling=lenient, max-affected=0" \
  -d '{"details":"lenient-max-affected"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.14")"
[[ "${lenient_max_status}" == "204" ]]
grep -qi '^Preference-Applied: handling=lenient' "${lenient_max_headers}"
rm -f "${lenient_max_headers}" "${lenient_max_body}"

spread_to_one="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,...projects(project_name:name)&id=eq.10")"
python3 - <<PY
import json
data=json.loads(${spread_to_one@Q})
assert data == [{"id": 10, "project_name": "core"}], data
PY

spread_to_one_aggregate="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=task_count:id.count(),...projects(project_name:name,project_count:id.count())")"
python3 - <<PY
import json
data=json.loads(${spread_to_one_aggregate@Q})
assert data == [{"task_count": 6, "project_name": "core", "project_count": 6}], data
PY

spread_to_many="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,...tasks(title)&tasks.order=id.asc&id=eq.1")"
python3 - <<PY
import json
data=json.loads(${spread_to_many@Q})
assert data == [{"id": 1, "title": ["design", "build", "rest-created", "csv-created", "custom-write", "tx-commit"]}], data
PY

spread_to_many_inner="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,...tasks!inner(task_title:title)&tasks.id=eq.10&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${spread_to_many_inner@Q})
assert data == [{"id": 1, "task_title": ["design"]}], data
PY

empty_spread_null="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,...tasks()&tasks=is.null&order=id.asc")"
python3 - <<PY
import json
data=json.loads(${empty_spread_null@Q})
assert data == [{"id": 2}], data
PY

nested_spread_to_many="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,...projects(project_name:name,...tasks(sibling_titles:title))&projects.tasks.order=id.asc&id=eq.10")"
python3 - <<PY
import json
data=json.loads(${nested_spread_to_many@Q})
assert data == [{"id": 10, "project_name": "core", "sibling_titles": ["design", "build", "rest-created", "csv-created", "custom-write", "tx-commit"]}], data
PY

spread_aggregate_error="$(api_get_error "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,...tasks(id.count(),id.max())&id=eq.1" 400)"
BODY="${spread_aggregate_error}" python3 - <<'PY'
import json
import os
data=json.loads(os.environ["BODY"])
assert data["code"] == "PGRST127", data
assert data["message"] == "Feature not implemented", data
assert data["details"] == "Aggregates are not implemented for one-to-many or many-to-many spreads.", data
PY

aggregate="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=project_id,id.max(),id.count()&order=project_id.asc")"
python3 - <<PY
import json
data=json.loads(${aggregate@Q})
assert data == [{"project_id": 1, "max": 17, "count": 6}], data
PY

json_aggregate="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=metadata-%3E%3Erank::integer.sum()")"
python3 - <<PY
import json
data=json.loads(${json_aggregate@Q})
assert data == [{"sum": 3}], data
PY

embedded_aggregate="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/projects?select=id,tasks(count(),id.max())&id=eq.1")"
python3 - <<PY
import json
data=json.loads(${embedded_aggregate@Q})
assert data == [{"id": 1, "tasks": [{"count": 6, "max": 17}]}], data
PY

plan_headers="$(mktemp)"
plan_body="$(mktemp)"
curl -fsS -D "${plan_headers}" -o "${plan_body}" \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: application/vnd.pgrst.plan+json; for=\"application/json\"; options=verbose|settings" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id,title&id=eq.10"
grep -qi '^Content-Type: application/vnd.pgrst.plan+json; for="application/json"; options=verbose|settings; charset=utf-8' "${plan_headers}"
python3 - <<PY
import json
data=json.load(open(${plan_body@Q}))
assert isinstance(data, list) and "Plan" in data[0], data
PY
rm -f "${plan_headers}" "${plan_body}"

profile_headers="$(mktemp)"
curl -fsS -D "${profile_headers}" -o /dev/null \
  -H "Authorization: Bearer ${token}" \
  -H "Accept-Profile: public" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=id&id=eq.10"
grep -qi '^Content-Profile: public' "${profile_headers}"
rm -f "${profile_headers}"

headers_only_headers="$(mktemp)"
headers_only_body="$(mktemp)"
headers_only_status="$(curl -sS -X POST -D "${headers_only_headers}" -o "${headers_only_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: return=headers-only" \
  -d '{"id":15,"project_id":1,"title":"headers-only"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?select=title")"
[[ "${headers_only_status}" == "201" ]]
grep -qi '^Location: /tasks?id=eq.15' "${headers_only_headers}"
grep -qi '^Content-Range: \*/\*' "${headers_only_headers}"
grep -qi '^Preference-Applied: return=headers-only' "${headers_only_headers}"
if grep -qi '^Content-Type:' "${headers_only_headers}"; then
  echo "headers-only response should not include Content-Type" >&2
  exit 1
fi
[[ ! -s "${headers_only_body}" ]]
rm -f "${headers_only_headers}" "${headers_only_body}"

put_update_body="$(mktemp)"
put_update_headers="$(mktemp)"
put_update_status="$(curl -sS -X PUT -D "${put_update_headers}" -o "${put_update_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: return=representation" \
  -d '{"id":12,"project_id":1,"title":"put-updated"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.12&select=id,title")"
[[ "${put_update_status}" == "200" ]]
grep -qi '^Preference-Applied: return=representation' "${put_update_headers}"
python3 - <<PY
import json
data=json.load(open(${put_update_body@Q}))
assert data == [{"id": 12, "title": "put-updated"}], data
PY
rm -f "${put_update_headers}" "${put_update_body}"

put_insert_body="$(mktemp)"
put_insert_status="$(curl -sS -X PUT -o "${put_insert_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: return=representation" \
  -d '{"id":16,"project_id":1,"title":"put-created"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.16&select=id,title")"
[[ "${put_insert_status}" == "201" ]]
python3 - <<PY
import json
data=json.load(open(${put_insert_body@Q}))
assert data == [{"id": 16, "title": "put-created"}], data
PY
rm -f "${put_insert_body}"

put_only_pk_update_body="$(mktemp)"
put_only_pk_update_status="$(curl -sS -X PUT -o "${put_only_pk_update_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: return=representation" \
  -d '[{"id":1}]' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/only_pk?id=eq.1&select=id")"
[[ "${put_only_pk_update_status}" == "200" ]]
python3 - <<PY
import json
data=json.load(open(${put_only_pk_update_body@Q}))
assert data == [{"id": 1}], data
PY
rm -f "${put_only_pk_update_body}"

put_only_pk_insert_body="$(mktemp)"
put_only_pk_insert_status="$(curl -sS -X PUT -o "${put_only_pk_insert_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: return=representation" \
  -d '[{"id":2}]' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/only_pk?id=eq.2&select=id")"
[[ "${put_only_pk_insert_status}" == "201" ]]
python3 - <<PY
import json
data=json.load(open(${put_only_pk_insert_body@Q}))
assert data == [{"id": 2}], data
PY
rm -f "${put_only_pk_insert_body}"

post_only_pk_upsert_body="$(mktemp)"
post_only_pk_upsert_status="$(curl -sS -X POST -o "${post_only_pk_upsert_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -H "Prefer: resolution=merge-duplicates" \
  -H "Prefer: return=representation" \
  -d '[{"id":1},{"id":3}]' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/only_pk?select=id")"
[[ "${post_only_pk_upsert_status}" == "201" ]]
python3 - <<PY
import json
data=json.load(open(${post_only_pk_upsert_body@Q}))
assert {row["id"] for row in data} == {1, 3}, data
PY
rm -f "${post_only_pk_upsert_body}"

put_limit_body="$(mktemp)"
put_limit_status="$(curl -sS -X PUT -o "${put_limit_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -d '{"id":16,"project_id":1,"title":"bad"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.16&limit=1")"
[[ "${put_limit_status}" == "400" ]]
python3 - <<PY
import json
data=json.load(open(${put_limit_body@Q}))
assert data["code"] == "PGRST114", data
PY
rm -f "${put_limit_body}"

put_filter_body="$(mktemp)"
put_filter_status="$(curl -sS -X PUT -o "${put_filter_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -d '{"id":16,"project_id":1,"title":"bad"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?project_id=eq.1")"
[[ "${put_filter_status}" == "405" ]]
python3 - <<PY
import json
data=json.load(open(${put_filter_body@Q}))
assert data["code"] == "PGRST105", data
PY
rm -f "${put_filter_body}"

put_mismatch_body="$(mktemp)"
put_mismatch_status="$(curl -sS -X PUT -o "${put_mismatch_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Content-Type: application/json" \
  -d '{"id":17,"project_id":1,"title":"bad"}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/tasks?id=eq.16")"
[[ "${put_mismatch_status}" == "400" ]]
python3 - <<PY
import json
data=json.load(open(${put_mismatch_body@Q}))
assert data["code"] == "PGRST115", data
PY
rm -f "${put_mismatch_body}"

openapi="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/")"
OPENAPI_BODY="${openapi}" python3 - <<'PY'
import json, os
spec=json.loads(os.environ["OPENAPI_BODY"])
assert spec["swagger"] == "2.0", spec
assert spec["basePath"] == "/", spec
assert "application/json" in spec["consumes"], spec
assert "/projects" in spec["paths"], spec["paths"].keys()
assert "/rpc/search_tasks" in spec["paths"], spec["paths"].keys()
assert "tasks" in spec["definitions"], spec["definitions"].keys()
PY

"${psql_tenant[@]}" <<'SQL'
alter table tasks add column channel_reload_marker text;
SQL
channel_reloaded=false
for _ in $(seq 1 30); do
  "${psql_tenant[@]}" -c "notify pgrst, 'reload schema'" >/dev/null
  sleep 0.2
  openapi_after_notify="$(api_get "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/")"
  if OPENAPI_BODY="${openapi_after_notify}" python3 - <<'PY'
import json, os, sys
spec=json.loads(os.environ["OPENAPI_BODY"])
props=spec["definitions"]["tasks"]["properties"]
sys.exit(0 if "channel_reload_marker" in props else 1)
PY
  then
    channel_reloaded=true
    break
  fi
done
if [[ "${channel_reloaded}" != "true" ]]; then
  echo "schema cache did not reload after db-channel notification" >&2
  exit 1
fi

kill "${app_pid}" >/dev/null 2>&1 || true
wait "${app_pid}" >/dev/null 2>&1 || true
app_pid=""

AUTH_REQUIRED=true \
POSTGREST_COMPAT_PROFILE=v15 \
SHARED_JWT_MASTER_SECRET="${MASTER_SECRET}" \
LISTEN_ADDR="127.0.0.1:${APP_PORT}" \
DB_HOST=127.0.0.1 \
DB_PORT="${PG_PORT}" \
DB_USER=postgres \
DB_PASSWORD=postgres \
DB_SSLMODE=disable \
DB_MAX_ROWS=1 \
DB_TX_END=commit-allow-override \
DB_AGGREGATES_ENABLED=true \
DB_PLAN_ENABLED=true \
OPENAPI_MODE=follow-privileges \
DB_ROOT_SPEC=root \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >>"${APP_LOG}" 2>&1 &
app_pid=$!

for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${APP_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${APP_PORT}/health" >/dev/null

root_options_headers="$(mktemp)"
root_options_status="$(curl -sS -X OPTIONS -D "${root_options_headers}" -o /dev/null -w '%{http_code}' \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/")"
[[ "${root_options_status}" == "200" ]]
grep -qi '^Allow: OPTIONS,GET,HEAD,POST' "${root_options_headers}"
rm -f "${root_options_headers}"

root_spec_headers="$(mktemp)"
root_spec_body="$(mktemp)"
root_spec_status="$(curl -sS -D "${root_spec_headers}" -o "${root_spec_body}" -w '%{http_code}' \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: application/openapi+json" \
  "http://127.0.0.1:${APP_PORT}/p/${PROJECT_REF}/rest/v1/")"
[[ "${root_spec_status}" == "200" ]]
grep -qi '^Content-Type: application/openapi+json; charset=utf-8' "${root_spec_headers}"
python3 - <<PY
import json
data=json.load(open(${root_spec_body@Q}))
assert data == {"swagger": "2.0", "info": {"title": "shared-rest root spec"}}, data
PY
rm -f "${root_spec_headers}" "${root_spec_body}"

echo "local postgres e2e passed on http://127.0.0.1:${APP_PORT}"
