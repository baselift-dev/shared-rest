#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/shared-rest"
PG_CONTAINER="${PG_CONTAINER:-shared-rest-native-conf-pg}"
NATIVE_CONTAINER="${NATIVE_CONTAINER:-shared-rest-native-conf-postgrest}"
PG_PORT="${PG_PORT:-55543}"
SHARED_PORT="${SHARED_PORT:-33380}"
NATIVE_PORT="${NATIVE_PORT:-33381}"
POSTGREST_IMAGE="${POSTGREST_IMAGE:-postgrest/postgrest:v12.2.3}"
APP_LOG="${ROOT}/tmp/native-conformance-shared-rest.log"

cleanup() {
  if [[ -n "${shared_pid:-}" ]]; then
    kill "${shared_pid}" >/dev/null 2>&1 || true
  fi
  docker rm -f "${PG_CONTAINER}" "${NATIVE_CONTAINER}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

mkdir -p "${ROOT}/tmp"
if [[ ! -x "${BIN}" ]]; then
  (cd "${ROOT}" && make build)
fi

docker rm -f "${PG_CONTAINER}" "${NATIVE_CONTAINER}" >/dev/null 2>&1 || true
docker run -d --name "${PG_CONTAINER}" \
  -e POSTGRES_PASSWORD=postgres \
  -p "127.0.0.1:${PG_PORT}:5432" \
  postgres:16-alpine >/dev/null

for _ in $(seq 1 100); do
  if docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done

psql_root=(psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/postgres" -v ON_ERROR_STOP=1 -q)
for _ in $(seq 1 100); do
  if "${psql_root[@]}" -c 'select 1' >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
"${psql_root[@]}" <<'SQL'
create database tenant_demo;
SQL

psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/tenant_demo" -v ON_ERROR_STOP=1 -q <<'SQL'
create role anon nologin;
create role authenticated nologin;
create table projects (id integer primary key, name text not null);
create table tasks (id integer primary key, project_id integer not null references projects(id), title text not null);
create table tags (id integer primary key, name text not null);
create table task_tags (task_id integer not null references tasks(id), tag_id integer not null references tags(id), primary key(task_id, tag_id));
insert into projects values (1, 'core'), (2, 'edge');
insert into tasks values (10, 1, 'design'), (11, 1, 'build'), (12, 1, 'ship'), (20, 2, 'deploy');
insert into tags values (100, 'api'), (101, 'go');
insert into task_tags values (10,100), (10,101), (11,101);
create or replace function project_task_summary(projects) returns setof tasks language sql stable as $$
  select * from tasks where project_id = $1.id order by id
$$;
create or replace function echo_scalar(v text) returns text language sql stable as $$ select v $$;
grant usage on schema public to anon, authenticated;
grant select on all tables in schema public to anon, authenticated;
grant execute on all functions in schema public to anon, authenticated;
SQL

AUTH_REQUIRED=false \
LISTEN_ADDR="127.0.0.1:${SHARED_PORT}" \
DB_HOST=127.0.0.1 \
DB_PORT="${PG_PORT}" \
DB_USER=postgres \
DB_PASSWORD=postgres \
DB_SSLMODE=disable \
DB_MAX_ROWS=1 \
DB_AGGREGATES_ENABLED=true \
DB_PLAN_ENABLED=true \
OPENAPI_MODE=follow-privileges \
TENANT_GUARD_SQL= \
"${BIN}" >"${APP_LOG}" 2>&1 &
shared_pid=$!

for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${SHARED_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${SHARED_PORT}/health" >/dev/null

docker run -d --name "${NATIVE_CONTAINER}" --network host \
  -e PGRST_DB_URI="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/tenant_demo" \
  -e PGRST_DB_SCHEMAS=public \
  -e PGRST_DB_ANON_ROLE=anon \
  -e PGRST_DB_MAX_ROWS=1 \
  -e PGRST_DB_AGGREGATES_ENABLED=true \
  -e PGRST_SERVER_PORT="${NATIVE_PORT}" \
  "${POSTGREST_IMAGE}" >/dev/null

for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${NATIVE_PORT}/" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -fsS "http://127.0.0.1:${NATIVE_PORT}/" >/dev/null

SHARED_PORT="${SHARED_PORT}" NATIVE_PORT="${NATIVE_PORT}" python3 - <<'PY'
import json, os, sys, urllib.error, urllib.request

SHARED=f"http://127.0.0.1:{os.environ['SHARED_PORT']}/p/demo/rest/v1"
NATIVE=f"http://127.0.0.1:{os.environ['NATIVE_PORT']}"

def req(base, path, headers=None):
    request=urllib.request.Request(base+path, headers=headers or {}, method='GET')
    try:
        with urllib.request.urlopen(request, timeout=10) as r:
            status=r.status
            headers_out={k.lower(): v for k,v in r.headers.items()}
            body=r.read().decode()
    except urllib.error.HTTPError as e:
        status=e.code
        headers_out={k.lower(): v for k,v in e.headers.items()}
        body=e.read().decode()
    try:
        parsed=json.loads(body) if body else None
    except Exception:
        parsed=body
    return status, headers_out, parsed

def first_diff(left, right, path='$'):
    if type(left) is not type(right):
        return f'{path}: type {type(left).__name__} != {type(right).__name__}'
    if isinstance(left, dict):
        if left.keys() != right.keys():
            return f'{path}: keys {sorted(left.keys())} != {sorted(right.keys())}'
        for key in left:
            diff=first_diff(left[key], right[key], f'{path}.{key}')
            if diff:
                return diff
        return None
    if isinstance(left, list):
        if len(left) != len(right):
            return f'{path}: length {len(left)} != {len(right)}'
        for index, (left_item, right_item) in enumerate(zip(left, right)):
            diff=first_diff(left_item, right_item, f'{path}[{index}]')
            if diff:
                return diff
        return None
    if left != right:
        return f'{path}: {left!r} != {right!r}'
    return None

cases=[
 ('top_level_max_rows','/projects?select=id,name&order=id.asc',{}),
 ('to_many_embed_cap','/projects?select=id,tasks(id,title)&id=eq.1&tasks.order=id.asc',{}),
 ('many_to_many_embed_cap','/tasks?select=id,tags(id,name)&id=eq.10&tags.order=id.asc',{}),
 ('computed_relationship_cap','/projects?select=id,project_task_summary(id,title)&id=eq.1',{}),
     ('to_many_spread_current_source','/projects?select=id,...tasks(title)&id=eq.1',{}),
 ('standard_range','/projects?select=id,name&order=id.asc',{'Range-Unit':'items','Range':'0-0'}),
 ('rpc_scalar_get','/rpc/echo_scalar?v=hello',{}),
 ('openapi_root','/',{'Accept':'application/openapi+json'}),
 ('missing_relation_current_source','/missing_table?select=id',{}),
]

fail=[]
for name,path,headers in cases:
    s=req(SHARED,path,headers)
    n=req(NATIVE,path,headers)
    if name == 'openapi_root':
        shared_spec=json.loads(json.dumps(s[2])) if isinstance(s[2],dict) else {}
        native_spec=json.loads(json.dumps(n[2])) if isinstance(n[2],dict) else {}
        shared_host=shared_spec.pop('host', None)
        native_host=native_spec.pop('host', None)
        def normalize_current_source(value):
            if isinstance(value, dict):
                out={key: normalize_current_source(item) for key,item in value.items()}
                if out.get('format') == 'int32':
                    out['format']='integer'
                elif out.get('format') == 'int64':
                    out['format']='bigint'
                # This harness compares the current v15 profile with a native
                # v12 control. Version identity is covered by profile-specific
                # WAI and v12 gates, so normalize only this known version drift.
                if isinstance(out.get('version'), str):
                    out['version']='<compat-profile-version>'
                if out.get('url') in {
                    'https://postgrest.org/en/v12/references/api.html',
                    'https://postgrest.org/en/latest/references/api.html',
                }:
                    out['url']='https://postgrest.org/references/api.html'
                if out.get('name') == 'Prefer' and out.get('description') == 'Preference' and out.get('enum') == ['params=single-object']:
                    out.pop('enum')
                return out
            if isinstance(value, list):
                return [normalize_current_source(item) for item in value]
            return value
        shared_spec=normalize_current_source(shared_spec)
        native_spec=normalize_current_source(native_spec)
        ok = (
            s[0] == n[0] == 200 and
            isinstance(s[2],dict) and isinstance(n[2],dict) and
            shared_spec == native_spec and
            shared_host == f'127.0.0.1:{os.environ["SHARED_PORT"]}' and
            native_host == f'0.0.0.0:{os.environ["NATIVE_PORT"]}'
        )
    elif name == 'missing_relation_current_source':
        shared_ok = (
            s[0] == 404 and isinstance(s[2], dict) and
            s[2].get('code') == 'PGRST205'
        )
        native_ok = (
            (n[0] == s[0] and n[2] == s[2]) or
            (n[0] == 404 and isinstance(n[2], dict) and n[2].get('code') == '42P01')
        )
        ok = shared_ok and native_ok
    elif name == 'to_many_spread_current_source':
        shared_ok = s[0] == 200 and s[2] == [{'id': 1, 'title': ['design', 'build', 'ship']}]
        native_ok = (
            (n[0] == s[0] and n[2] == s[2]) or
            (n[0] == 400 and isinstance(n[2], dict) and n[2].get('code') == 'PGRST119')
        )
        ok = shared_ok and native_ok
    elif name in ('rpc_scalar_get','standard_range'):
        ok = (
            s[0] == n[0] and s[2] == n[2] and
            s[1].get('range-unit') == n[1].get('range-unit') and
            s[1].get('content-range') == n[1].get('content-range')
        )
    else:
        ok = s[0] == n[0] and s[2] == n[2]
    print(f'{name}: {"PASS" if ok else "FAIL"}')
    if not ok:
        if name == 'openapi_root':
            print('openapi_first_diff: '+str(first_diff(shared_spec, native_spec)))
        print(json.dumps({'shared': {'status': s[0], 'headers': s[1], 'body': s[2]}, 'native': {'status': n[0], 'headers': n[1], 'body': n[2]}}, ensure_ascii=False, sort_keys=True))
        fail.append(name)
if fail:
    print('failed cases: '+', '.join(fail), file=sys.stderr)
    sys.exit(1)
PY

echo "native conformance passed against ${POSTGREST_IMAGE}"
