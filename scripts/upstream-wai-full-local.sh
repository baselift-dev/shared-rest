#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/shared-rest"
POSTGREST_SOURCE_DIR="${POSTGREST_SOURCE_DIR:-${ROOT}/../postgrest}"
PG_IMAGE="${PG_IMAGE:-postgis/postgis:15-3.4-alpine}"
PG_CONTAINER="${PG_CONTAINER:-shared-rest-upstream-wai-full-pg}"
PG_PORT="${PG_PORT:-25943}"
BASE_PORT="${BASE_PORT:-26000}"
DB_NAME="${DB_NAME:-tenant_demo}"
PROJECT_REF="${PROJECT_REF:-demo}"
SMOKE_ONLY=false
KEEP_RUNNING=false

usage() {
  cat <<'EOF'
usage:
  scripts/upstream-wai-full-local.sh [--smoke-only] [--keep-running] [--] [extra upstream-wai args]

Starts a local PostGIS fixture database, loads the official upstream PostgREST
test fixtures, starts shared-rest profile services matching upstream
SpecHelper AppConfig variants, then runs:

  scripts/upstream-wai-conformance.sh --scope full

Options:
  --smoke-only     Only start every profile and check /health plus root reachability.
  --keep-running   Keep profiles alive after --smoke-only until interrupted.

Environment:
  POSTGREST_SOURCE_DIR  Upstream postgrest checkout. Default: ../postgrest
  PG_IMAGE              PostgreSQL/PostGIS image. Default: postgis/postgis:15-3.4-alpine
  PG_PORT               Host port for the fixture database. Default: 25943
  BASE_PORT             First shared-rest profile port. Default: 26000
  PG_CONTAINER          Local Docker container name.
  UPSTREAM_WAI_FULL_LOG  Full runtime log path. Default:
                         tmp/upstream-wai-full.latest.log
EOF
}

current_source_digest() {
  python3 - <<'PY'
import hashlib
from pathlib import Path

root = Path.cwd()
roots = [
    root / "Dockerfile",
    root / "Makefile",
    root / "go.mod",
    root / "go.sum",
    root / ".dockerignore",
    root / "cmd",
    root / "internal",
    root / "scripts",
]
files = []
for item in roots:
    if item.is_file():
        files.append(item)
    elif item.is_dir():
        files.extend(path for path in item.rglob("*") if path.is_file())

outer = hashlib.sha256()
for path in sorted(files, key=lambda p: str(p.relative_to(root))):
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    outer.update(f"{digest}  {path.relative_to(root).as_posix()}\n".encode())

print(outer.hexdigest())
PY
}

extra_args=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --smoke-only)
      SMOKE_ONLY=true
      shift
      ;;
    --keep-running)
      KEEP_RUNNING=true
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      extra_args+=("$@")
      break
      ;;
    *)
      extra_args+=("$1")
      shift
      ;;
  esac
done

if [[ ! -d "${POSTGREST_SOURCE_DIR}/test/spec/fixtures" ]]; then
  echo "missing PostgREST source fixtures: ${POSTGREST_SOURCE_DIR}/test/spec/fixtures" >&2
  exit 1
fi

mkdir -p "${ROOT}/tmp"
(cd "${ROOT}" && make build)

FIXTURE_JWT_SECRET="reallyreallyreallyreallyverysafe"
ASYM_JWK='{"alg":"RS256","e":"AQAB","key_ops":["verify"],"kty":"RSA","n":"0etQ2Tg187jb04MWfpuogYGV75IFrQQBxQaGH75eq_FpbkyoLcEpRUEWSbECP2eeFya2yZ9vIO5ScD-lPmovePk4Aa4SzZ8jdjhmAbNykleRPCxMg0481kz6PQhnHRUv3nF5WP479CnObJKqTVdEagVL66oxnX9VhZG9IZA7k0Th5PfKQwrKGyUeTGczpOjaPqbxlunP73j9AfnAt4XCS8epa-n3WGz1j-wfpr_ys57Aq-zBCfqP67UYzNpeI1AoXsJhD9xSDOzvJgFRvc3vm2wjAW4LEMwi48rCplamOpZToIHEPIaPzpveYQwDnB1HFTR1ove9bpKJsHmi-e2uzQ","use":"sig"}'
ASYM_JWK_SET='{"keys":[{"alg":"RS256","e":"AQAB","key_ops":["verify"],"kty":"RSA","n":"0etQ2Tg187jb04MWfpuogYGV75IFrQQBxQaGH75eq_FpbkyoLcEpRUEWSbECP2eeFya2yZ9vIO5ScD-lPmovePk4Aa4SzZ8jdjhmAbNykleRPCxMg0481kz6PQhnHRUv3nF5WP479CnObJKqTVdEagVL66oxnX9VhZG9IZA7k0Th5PfKQwrKGyUeTGczpOjaPqbxlunP73j9AfnAt4XCS8epa-n3WGz1j-wfpr_ys57Aq-zBCfqP67UYzNpeI1AoXsJhD9xSDOzvJgFRvc3vm2wjAW4LEMwi48rCplamOpZToIHEPIaPzpveYQwDnB1HFTR1ove9bpKJsHmi-e2uzQ","use":"sig"}]}'
ALLOWED_ROLES="postgrest_test_anonymous,postgrest_test_default_role,postgrest_test_author,postgrest_test_superuser"

pids=()
profile_names=()
profile_ports=()
cleanup() {
  for pid in "${pids[@]:-}"; do
    kill "${pid}" >/dev/null 2>&1 || true
  done
  docker rm -f "${PG_CONTAINER}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

docker rm -f "${PG_CONTAINER}" >/dev/null 2>&1 || true
docker run -d --name "${PG_CONTAINER}" \
  -e POSTGRES_PASSWORD=postgres \
  -p "127.0.0.1:${PG_PORT}:5432" \
  "${PG_IMAGE}" >/dev/null

for _ in $(seq 1 120); do
  if docker exec "${PG_CONTAINER}" pg_isready -U postgres >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done

psql_root=(psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/postgres" -v ON_ERROR_STOP=1 -q)
for _ in $(seq 1 100); do
  if "${psql_root[@]}" -c "select 1" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
"${psql_root[@]}" -c "select 1" >/dev/null
"${psql_root[@]}" <<SQL
create database ${DB_NAME};
SQL

(
  cd "${POSTGREST_SOURCE_DIR}/test/spec/fixtures"
  psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}" \
    -v ON_ERROR_STOP=1 \
    -v DBNAME="${DB_NAME}" \
    -v PGUSER=postgres \
    -q \
    -o /dev/null \
    -f load.sql
)

psql_tenant=(psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}" -v ON_ERROR_STOP=1 -q)
"${psql_tenant[@]}" <<'SQL'
vacuum analyze;
analyze test.items;
analyze test.child_entities;
analyze test.projects;
create or replace function test.load_safeupdate() returns void language plpgsql as $$ begin end; $$;
SQL

DB_URI="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}?sslmode=disable"

profile_url() {
  local port="$1"
  printf 'http://127.0.0.1:%s/p/%s/rest/v1' "${port}" "${PROJECT_REF}"
}

wait_profile() {
  local name="$1"
  local port="$2"
  local log="$3"
  for _ in $(seq 1 160); do
    if curl -fsS "http://127.0.0.1:${port}/health" >/dev/null 2>&1; then
      return 0
    fi
    if ! kill -0 "${pids[-1]}" >/dev/null 2>&1; then
      echo "profile ${name} exited early; log follows:" >&2
      sed -n '1,160p' "${log}" >&2 || true
      return 1
    fi
    sleep 0.1
  done
  echo "profile ${name} did not become healthy; log follows:" >&2
  sed -n '1,160p' "${log}" >&2 || true
  return 1
}

start_profile() {
  local name="$1"
  local port="$2"
  local log="${ROOT}/tmp/upstream-wai-full-${name}.log"
  shift 2
  local -a envs=(
    "AUTH_REQUIRED=false"
    "POSTGREST_COMPAT_PROFILE=v15"
    "LISTEN_ADDR=127.0.0.1:${port}"
    "PGRST_DB_URI=${DB_URI}"
    "PGRST_DB_SCHEMAS=test"
    "PGRST_DB_EXTRA_SEARCH_PATH="
    "PGRST_DB_ANON_ROLE=postgrest_test_anonymous"
    "ALLOWED_DB_ROLES=${ALLOWED_ROLES}"
    "PGRST_DB_MAX_ROWS=0"
    "PGRST_DB_PRE_REQUEST=test.switch_role"
    "PGRST_DB_TX_END=rollback-allow-override"
    "PGRST_JWT_SECRET=${FIXTURE_JWT_SECRET}"
    "PGRST_DB_PLAN_ENABLED=false"
    "PGRST_DB_AGGREGATES_ENABLED=false"
    "PGRST_SERVER_TIMING_ENABLED=true"
    "APP_SETTINGS=app_host=localhost,external_api_secret=0123456789abcdef"
    "CORS_ALLOWED_HEADERS=Authorization"
    "CORS_EXPOSE_HEADERS=Content-Encoding,Content-Location,Content-Range,Content-Type,Date,Location,Server,Transfer-Encoding,Range-Unit"
    "TENANT_GUARD_SQL="
    "REQUEST_TIMEOUT=60s"
    "SCHEMA_CACHE_TTL=30s"
    "$@"
  )
  env "${envs[@]}" "${BIN}" >"${log}" 2>&1 &
  pids+=("$!")
  profile_names+=("${name}")
  profile_ports+=("${port}")
  wait_profile "${name}" "${port}" "${log}"
}

port_for() {
  local offset="$1"
  echo $((BASE_PORT + offset))
}

start_profile base "$(port_for 0)"
start_profile max_rows "$(port_for 1)" "PGRST_DB_MAX_ROWS=2"
start_profile unicode "$(port_for 2)" "PGRST_DB_SCHEMAS=تست"
start_profile openapi_disabled "$(port_for 3)" "PGRST_OPENAPI_MODE=disabled"
start_profile openapi_ignore_priv "$(port_for 4)" "PGRST_OPENAPI_MODE=ignore-privileges" "PGRST_DB_SCHEMAS=test,v1"
start_profile openapi_proxy "$(port_for 5)" "PGRST_OPENAPI_SERVER_PROXY_URI=https://postgrest.com/openapi.json"
start_profile openapi_security "$(port_for 6)" "PGRST_OPENAPI_SECURITY_ACTIVE=true"
start_profile no_anon "$(port_for 7)" "AUTH_REQUIRED=true"
start_profile no_jwt_secret "$(port_for 8)" "PGRST_JWT_SECRET="
start_profile binary_jwt "$(port_for 9)"
start_profile audience_jwt "$(port_for 10)" "PGRST_JWT_AUD=youraudience"
start_profile asymmetric_jwk "$(port_for 11)" "AUTH_REQUIRED=true" "PGRST_JWT_SECRET=" "PGRST_JWT_JWKS=${ASYM_JWK}"
start_profile asymmetric_jwk_set "$(port_for 12)" "AUTH_REQUIRED=true" "PGRST_JWT_SECRET=" "PGRST_JWT_JWKS=${ASYM_JWK_SET}"
start_profile extra_search_path "$(port_for 13)" 'PGRST_DB_EXTRA_SEARCH_PATH=public,extensions,EXTRA "@/\#~_-'
start_profile root_spec "$(port_for 14)" "PGRST_DB_ROOT_SPEC=root"
start_profile response_headers "$(port_for 15)" "PGRST_DB_PRE_REQUEST=custom_headers"
start_profile multiple_schema "$(port_for 16)" 'PGRST_DB_SCHEMAS=v1,v2,SPECIAL "@/\#~_-'
start_profile plan_enabled "$(port_for 17)" "PGRST_DB_PLAN_ENABLED=true"
start_profile observability "$(port_for 18)" "PGRST_SERVER_TRACE_HEADER=X-Request-Id"
start_profile server_timing "$(port_for 19)" "PGRST_DB_PLAN_ENABLED=true"
start_profile aggregates_enabled "$(port_for 20)" "PGRST_DB_AGGREGATES_ENABLED=true"
start_profile timezone_disabled "$(port_for 21)" "PGRST_DB_TIMEZONE_ENABLED=false"
start_profile tx_disallow_rollback "$(port_for 22)" "PGRST_DB_TX_END=commit"
start_profile tx_force_rollback "$(port_for 23)" "PGRST_DB_TX_END=rollback"
start_profile pg_safeupdate "$(port_for 24)" "PGRST_DB_PRE_REQUEST=test.load_safeupdate"

for i in "${!profile_names[@]}"; do
  name="${profile_names[$i]}"
  port="${profile_ports[$i]}"
  status="$(curl -sS -o /dev/null -w "%{http_code}" "$(profile_url "${port}")/" || true)"
  if [[ "${status}" == "000" ]]; then
    echo "profile ${name} root check failed" >&2
    exit 1
  fi
  printf '%-24s %s\n' "${name}" "$(profile_url "${port}")"
done

if [[ "${SMOKE_ONLY}" == "true" ]]; then
  echo "upstream WAI full local profile smoke passed"
  if [[ "${KEEP_RUNNING}" == "true" ]]; then
    echo "profiles are running; press Ctrl-C to stop"
    while true; do sleep 3600; done
  fi
  exit 0
fi

WAI_LOG="${UPSTREAM_WAI_FULL_LOG:-${ROOT}/tmp/upstream-wai-full.latest.log}"
SOURCE_DIGEST="$(cd "${ROOT}" && current_source_digest)"
{
  echo "source_digest=${SOURCE_DIGEST}"
  echo "writing upstream WAI full runtime log to ${WAI_LOG}"
} | tee "${WAI_LOG}"

SHARED_REST_BASE_URL="$(profile_url "$(port_for 0)")" \
SHARED_REST_BASE_URL_MAX_ROWS="$(profile_url "$(port_for 1)")" \
SHARED_REST_BASE_URL_UNICODE="$(profile_url "$(port_for 2)")" \
SHARED_REST_BASE_URL_OPENAPI_DISABLED="$(profile_url "$(port_for 3)")" \
SHARED_REST_BASE_URL_OPENAPI_IGNORE_PRIV="$(profile_url "$(port_for 4)")" \
SHARED_REST_BASE_URL_OPENAPI_PROXY="$(profile_url "$(port_for 5)")" \
SHARED_REST_BASE_URL_OPENAPI_SECURITY="$(profile_url "$(port_for 6)")" \
SHARED_REST_BASE_URL_NO_ANON="$(profile_url "$(port_for 7)")" \
SHARED_REST_BASE_URL_NO_JWT_SECRET="$(profile_url "$(port_for 8)")" \
SHARED_REST_BASE_URL_BINARY_JWT="$(profile_url "$(port_for 9)")" \
SHARED_REST_BASE_URL_AUDIENCE_JWT="$(profile_url "$(port_for 10)")" \
SHARED_REST_BASE_URL_ASYMMETRIC_JWK="$(profile_url "$(port_for 11)")" \
SHARED_REST_BASE_URL_ASYMMETRIC_JWK_SET="$(profile_url "$(port_for 12)")" \
SHARED_REST_BASE_URL_EXTRA_SEARCH_PATH="$(profile_url "$(port_for 13)")" \
SHARED_REST_BASE_URL_ROOT_SPEC="$(profile_url "$(port_for 14)")" \
SHARED_REST_BASE_URL_RESPONSE_HEADERS="$(profile_url "$(port_for 15)")" \
SHARED_REST_BASE_URL_MULTIPLE_SCHEMA="$(profile_url "$(port_for 16)")" \
SHARED_REST_BASE_URL_PLAN_ENABLED="$(profile_url "$(port_for 17)")" \
SHARED_REST_BASE_URL_OBSERVABILITY="$(profile_url "$(port_for 18)")" \
SHARED_REST_BASE_URL_SERVER_TIMING="$(profile_url "$(port_for 19)")" \
SHARED_REST_BASE_URL_AGGREGATES_ENABLED="$(profile_url "$(port_for 20)")" \
SHARED_REST_BASE_URL_TIMEZONE_DISABLED="$(profile_url "$(port_for 21)")" \
SHARED_REST_BASE_URL_TX_DISALLOW_ROLLBACK="$(profile_url "$(port_for 22)")" \
SHARED_REST_BASE_URL_TX_FORCE_ROLLBACK="$(profile_url "$(port_for 23)")" \
SHARED_REST_BASE_URL_PG_SAFEUPDATE="$(profile_url "$(port_for 24)")" \
"${ROOT}/scripts/upstream-wai-conformance.sh" --scope full "${extra_args[@]}" 2>&1 | tee -a "${WAI_LOG}"
