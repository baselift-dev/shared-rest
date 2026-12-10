#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/shared-rest"
POSTGREST_SOURCE_DIR="${POSTGREST_SOURCE_DIR:-${ROOT}/../postgrest}"
POSTGREST_IMAGE="${POSTGREST_IMAGE:-postgrest/postgrest:v12.2.3}"
PG_IMAGE="${PG_IMAGE:-postgis/postgis:16-3.4-alpine}"
PG_CONTAINER="${PG_CONTAINER:-shared-rest-upstream-conf-pg}"
NATIVE_CONTAINER="${NATIVE_CONTAINER:-shared-rest-upstream-conf-postgrest}"
NATIVE_AUTH_CONTAINER="${NATIVE_AUTH_CONTAINER:-shared-rest-upstream-conf-postgrest-auth}"
NATIVE_NOANON_CONTAINER="${NATIVE_NOANON_CONTAINER:-shared-rest-upstream-conf-postgrest-noanon}"
NATIVE_UNICODE_CONTAINER="${NATIVE_UNICODE_CONTAINER:-shared-rest-upstream-conf-postgrest-unicode}"
default_ports() {
  python3 - <<'PY'
import socket

sockets = []
for _ in range(11):
    sock = socket.socket()
    sock.bind(("127.0.0.1", 0))
    sockets.append(sock)

print(" ".join(str(sock.getsockname()[1]) for sock in sockets))
PY
}

read -r DEFAULT_PG_PORT DEFAULT_SHARED_PORT DEFAULT_NATIVE_PORT DEFAULT_SHARED_AUTH_PORT DEFAULT_NATIVE_AUTH_PORT DEFAULT_SHARED_NOANON_PORT DEFAULT_NATIVE_NOANON_PORT DEFAULT_SHARED_UNICODE_PORT DEFAULT_NATIVE_UNICODE_PORT DEFAULT_SHARED_ASYM_PORT DEFAULT_SHARED_SAFEUPDATE_PORT < <(default_ports)
PG_PORT="${PG_PORT:-${DEFAULT_PG_PORT}}"
SHARED_PORT="${SHARED_PORT:-${DEFAULT_SHARED_PORT}}"
NATIVE_PORT="${NATIVE_PORT:-${DEFAULT_NATIVE_PORT}}"
SHARED_AUTH_PORT="${SHARED_AUTH_PORT:-${DEFAULT_SHARED_AUTH_PORT}}"
NATIVE_AUTH_PORT="${NATIVE_AUTH_PORT:-${DEFAULT_NATIVE_AUTH_PORT}}"
SHARED_NOANON_PORT="${SHARED_NOANON_PORT:-${DEFAULT_SHARED_NOANON_PORT}}"
NATIVE_NOANON_PORT="${NATIVE_NOANON_PORT:-${DEFAULT_NATIVE_NOANON_PORT}}"
SHARED_UNICODE_PORT="${SHARED_UNICODE_PORT:-${DEFAULT_SHARED_UNICODE_PORT}}"
NATIVE_UNICODE_PORT="${NATIVE_UNICODE_PORT:-${DEFAULT_NATIVE_UNICODE_PORT}}"
SHARED_ASYM_PORT="${SHARED_ASYM_PORT:-${DEFAULT_SHARED_ASYM_PORT}}"
SHARED_SAFEUPDATE_PORT="${SHARED_SAFEUPDATE_PORT:-${DEFAULT_SHARED_SAFEUPDATE_PORT}}"
DB_NAME="${DB_NAME:-tenant_demo}"
STRICT_BYTES="${STRICT_BYTES:-false}"
SHARED_FIXTURE_DB_MAX_ROWS="${SHARED_FIXTURE_DB_MAX_ROWS:-0}"
POSTGREST_COMPAT_PROFILE="${POSTGREST_COMPAT_PROFILE:-v15}"
SHARED_APP_SETTINGS="${SHARED_APP_SETTINGS-app_host=localhost}"
APP_LOG="${ROOT}/tmp/upstream-fixture-shared-rest.log"
AUTH_APP_LOG="${ROOT}/tmp/upstream-fixture-shared-rest-auth.log"
NOANON_APP_LOG="${ROOT}/tmp/upstream-fixture-shared-rest-noanon.log"
UNICODE_APP_LOG="${ROOT}/tmp/upstream-fixture-shared-rest-unicode.log"
ASYM_APP_LOG="${ROOT}/tmp/upstream-fixture-shared-rest-asym.log"
SAFEUPDATE_APP_LOG="${ROOT}/tmp/upstream-fixture-shared-rest-safeupdate.log"
UNICODE_NATIVE_CONF="${ROOT}/tmp/upstream-fixture-native-unicode.conf"
OPENAPI_PROXY_URI="${OPENAPI_PROXY_URI:-http://api.example.test/rest/v1}"
FIXTURE_JWT_SECRET="reallyreallyreallyreallyverysafe"
ASYM_JWK='{"alg":"RS256","e":"AQAB","key_ops":["verify"],"kty":"RSA","n":"0etQ2Tg187jb04MWfpuogYGV75IFrQQBxQaGH75eq_FpbkyoLcEpRUEWSbECP2eeFya2yZ9vIO5ScD-lPmovePk4Aa4SzZ8jdjhmAbNykleRPCxMg0481kz6PQhnHRUv3nF5WP479CnObJKqTVdEagVL66oxnX9VhZG9IZA7k0Th5PfKQwrKGyUeTGczpOjaPqbxlunP73j9AfnAt4XCS8epa-n3WGz1j-wfpr_ys57Aq-zBCfqP67UYzNpeI1AoXsJhD9xSDOzvJgFRvc3vm2wjAW4LEMwi48rCplamOpZToIHEPIaPzpveYQwDnB1HFTR1ove9bpKJsHmi-e2uzQ","use":"sig"}'
ASYM_TOKEN='eyJhbGciOiJSUzI1NiJ9.eyJyb2xlIjogInBvc3RncmVzdF90ZXN0X2F1dGhvciJ9Cg.CBOYWDvqgAR0YYnZnyDGTQi6AJLc2Pds6_eV3YuBG6I36mj_h05eLhkEKNEDA5ZteMzCiY83P60rC_xtxVd7B6vo3BeF5uoanPS3rrbuHzKPwzsrgrD_CqvEuJ4n7Q9epkQiLsNkcexneENZDRqFjbwZx3DrXiCWwlK3Ytr5NAIGxmy0od-0xNpb2U1nXQyO_Q3mumWFViRt4tmFn_3goDHNKG3Ha_AzImfUNvHnWL78kAc4rbn15vLtWXD8PwtSnZaB4lY4V6RfsaW937srQsmRetvytM1i_bHBnjkjQLAqGbXPyItjtlXPs0uGNBadE8-wgkLtfmSCC4v2DjUthw'

cleanup() {
  if [[ -n "${shared_pid:-}" ]]; then
    kill "${shared_pid}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${shared_auth_pid:-}" ]]; then
    kill "${shared_auth_pid}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${shared_noanon_pid:-}" ]]; then
    kill "${shared_noanon_pid}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${shared_unicode_pid:-}" ]]; then
    kill "${shared_unicode_pid}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${shared_asym_pid:-}" ]]; then
    kill "${shared_asym_pid}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${shared_safeupdate_pid:-}" ]]; then
    kill "${shared_safeupdate_pid}" >/dev/null 2>&1 || true
  fi
  docker rm -f "${PG_CONTAINER}" "${NATIVE_CONTAINER}" "${NATIVE_AUTH_CONTAINER}" "${NATIVE_NOANON_CONTAINER}" "${NATIVE_UNICODE_CONTAINER}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

if [[ ! -d "${POSTGREST_SOURCE_DIR}/test/spec/fixtures" ]]; then
  echo "missing PostgREST source fixtures: ${POSTGREST_SOURCE_DIR}/test/spec/fixtures" >&2
  exit 1
fi

mkdir -p "${ROOT}/tmp"
if [[ ! -x "${BIN}" ]]; then
  (cd "${ROOT}" && make build)
fi

docker rm -f "${PG_CONTAINER}" "${NATIVE_CONTAINER}" "${NATIVE_AUTH_CONTAINER}" "${NATIVE_NOANON_CONTAINER}" "${NATIVE_UNICODE_CONTAINER}" >/dev/null 2>&1 || true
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
psql_ready=false
for _ in $(seq 1 80); do
  if "${psql_root[@]}" -c "select 1" >/dev/null 2>&1; then
    psql_ready=true
    break
  fi
  sleep 0.25
done
if [[ "${psql_ready}" != "true" ]]; then
  "${psql_root[@]}" -c "select 1" >/dev/null
fi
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

psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}" -v ON_ERROR_STOP=1 -q -o /dev/null <<'SQL'
vacuum analyze;
SQL

DB_URI="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}?sslmode=disable"
ALLOWED_ROLES="postgrest_test_anonymous,postgrest_test_default_role,postgrest_test_author,postgrest_test_superuser"
NOANON_REGISTRY="${ROOT}/tmp/upstream-fixture-noanon-registry.json"
DB_URI="${DB_URI}" FIXTURE_JWT_SECRET="${FIXTURE_JWT_SECRET}" NOANON_REGISTRY="${NOANON_REGISTRY}" python3 - <<'PY'
import json
import os
from pathlib import Path

Path(os.environ["NOANON_REGISTRY"]).write_text(json.dumps({
    "projects": [{
        "ref": "demo",
        "dsn": os.environ["DB_URI"],
        "jwt_secret": os.environ["FIXTURE_JWT_SECRET"],
        "schemas": ["test"]
    }]
}) + "\n")
PY

AUTH_REQUIRED=false \
POSTGREST_COMPAT_PROFILE="${POSTGREST_COMPAT_PROFILE}" \
LISTEN_ADDR="127.0.0.1:${SHARED_PORT}" \
PGRST_DB_URI="${DB_URI}" \
PGRST_DB_SCHEMAS=test \
PGRST_DB_EXTRA_SEARCH_PATH=extensions \
PGRST_DB_ANON_ROLE=postgrest_test_anonymous \
ALLOWED_DB_ROLES="${ALLOWED_ROLES}" \
PGRST_DB_MAX_ROWS="${SHARED_FIXTURE_DB_MAX_ROWS}" \
PGRST_DB_PRE_REQUEST=test.switch_role \
PGRST_DB_TX_END=rollback-allow-override \
PGRST_JWT_SECRET="${FIXTURE_JWT_SECRET}" \
PGRST_DB_PLAN_ENABLED=true \
PGRST_DB_AGGREGATES_ENABLED=true \
PGRST_OPENAPI_SERVER_PROXY_URI="${OPENAPI_PROXY_URI}" \
PGRST_SERVER_TIMING_ENABLED=true \
PGRST_SERVER_TRACE_HEADER=X-Request-Id \
APP_SETTINGS="${SHARED_APP_SETTINGS}" \
CORS_ALLOWED_HEADERS=Authorization \
CORS_EXPOSE_HEADERS=Content-Encoding,Content-Location,Content-Range,Content-Type,Date,Location,Server,Transfer-Encoding,Range-Unit \
TENANT_GUARD_SQL= \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >"${APP_LOG}" 2>&1 &
shared_pid=$!

for _ in $(seq 1 120); do
  if curl -fsS "http://127.0.0.1:${SHARED_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${SHARED_PORT}/health" >/dev/null

docker run -d --name "${NATIVE_CONTAINER}" --network host \
  -e PGRST_DB_URI="${DB_URI}" \
  -e PGRST_DB_SCHEMAS=test \
  -e PGRST_DB_EXTRA_SEARCH_PATH=extensions \
  -e PGRST_DB_ANON_ROLE=postgrest_test_anonymous \
  -e PGRST_DB_PRE_REQUEST=test.switch_role \
  -e PGRST_DB_TX_END=rollback-allow-override \
  -e PGRST_JWT_SECRET="${FIXTURE_JWT_SECRET}" \
  -e PGRST_DB_PLAN_ENABLED=true \
  -e PGRST_DB_AGGREGATES_ENABLED=true \
  -e PGRST_OPENAPI_SERVER_PROXY_URI="${OPENAPI_PROXY_URI}" \
  -e PGRST_SERVER_TIMING_ENABLED=true \
  -e PGRST_SERVER_TRACE_HEADER=X-Request-Id \
  -e PGRST_SERVER_PORT="${NATIVE_PORT}" \
  "${POSTGREST_IMAGE}" >/dev/null

for _ in $(seq 1 120); do
  if curl -fsS "http://127.0.0.1:${NATIVE_PORT}/" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -fsS "http://127.0.0.1:${NATIVE_PORT}/" >/dev/null

AUTH_REQUIRED=false \
POSTGREST_COMPAT_PROFILE="${POSTGREST_COMPAT_PROFILE}" \
SHARED_JWT_MASTER_SECRET=dummy \
PROJECT_REGISTRY_FILE="${NOANON_REGISTRY}" \
LISTEN_ADDR="127.0.0.1:${SHARED_AUTH_PORT}" \
DB_HOST=127.0.0.1 \
DB_USER=postgres \
DB_PASSWORD=postgres \
PGRST_DB_SCHEMAS=test \
PGRST_DB_EXTRA_SEARCH_PATH=extensions \
PGRST_DB_ANON_ROLE=postgrest_test_anonymous \
ALLOWED_DB_ROLES="${ALLOWED_ROLES}" \
PGRST_DB_MAX_ROWS="${SHARED_FIXTURE_DB_MAX_ROWS}" \
PGRST_DB_PRE_REQUEST=test.switch_role \
PGRST_DB_TX_END=rollback-allow-override \
TENANT_GUARD_SQL= \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >"${AUTH_APP_LOG}" 2>&1 &
shared_auth_pid=$!

for _ in $(seq 1 120); do
  if curl -fsS "http://127.0.0.1:${SHARED_AUTH_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${SHARED_AUTH_PORT}/health" >/dev/null

docker run -d --name "${NATIVE_AUTH_CONTAINER}" --network host \
  -e PGRST_DB_URI="${DB_URI}" \
  -e PGRST_DB_SCHEMAS=test \
  -e PGRST_DB_EXTRA_SEARCH_PATH=extensions \
  -e PGRST_DB_ANON_ROLE=postgrest_test_anonymous \
  -e PGRST_DB_PRE_REQUEST=test.switch_role \
  -e PGRST_DB_TX_END=rollback-allow-override \
  -e PGRST_JWT_SECRET="${FIXTURE_JWT_SECRET}" \
  -e PGRST_SERVER_PORT="${NATIVE_AUTH_PORT}" \
  "${POSTGREST_IMAGE}" >/dev/null

for _ in $(seq 1 120); do
  if curl -sS "http://127.0.0.1:${NATIVE_AUTH_PORT}/" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -sS "http://127.0.0.1:${NATIVE_AUTH_PORT}/" >/dev/null

AUTH_REQUIRED=true \
POSTGREST_COMPAT_PROFILE="${POSTGREST_COMPAT_PROFILE}" \
SHARED_JWT_MASTER_SECRET=dummy \
PROJECT_REGISTRY_FILE="${NOANON_REGISTRY}" \
LISTEN_ADDR="127.0.0.1:${SHARED_NOANON_PORT}" \
DB_HOST=127.0.0.1 \
DB_USER=postgres \
DB_PASSWORD=postgres \
PGRST_DB_SCHEMAS=test \
PGRST_DB_EXTRA_SEARCH_PATH=extensions \
PGRST_DB_ANON_ROLE=postgrest_test_anonymous \
ALLOWED_DB_ROLES="${ALLOWED_ROLES}" \
PGRST_DB_MAX_ROWS="${SHARED_FIXTURE_DB_MAX_ROWS}" \
PGRST_DB_PRE_REQUEST=test.switch_role \
PGRST_DB_TX_END=rollback-allow-override \
TENANT_GUARD_SQL= \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >"${NOANON_APP_LOG}" 2>&1 &
shared_noanon_pid=$!

for _ in $(seq 1 120); do
  if curl -fsS "http://127.0.0.1:${SHARED_NOANON_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${SHARED_NOANON_PORT}/health" >/dev/null

docker run -d --name "${NATIVE_NOANON_CONTAINER}" --network host \
  -e PGRST_DB_URI="${DB_URI}" \
  -e PGRST_DB_SCHEMAS=test \
  -e PGRST_DB_EXTRA_SEARCH_PATH=extensions \
  -e PGRST_DB_PRE_REQUEST=test.switch_role \
  -e PGRST_DB_TX_END=rollback-allow-override \
  -e PGRST_JWT_SECRET="${FIXTURE_JWT_SECRET}" \
  -e PGRST_SERVER_PORT="${NATIVE_NOANON_PORT}" \
  "${POSTGREST_IMAGE}" >/dev/null

for _ in $(seq 1 120); do
  if curl -sS "http://127.0.0.1:${NATIVE_NOANON_PORT}/" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -sS "http://127.0.0.1:${NATIVE_NOANON_PORT}/" >/dev/null

AUTH_REQUIRED=false \
POSTGREST_COMPAT_PROFILE="${POSTGREST_COMPAT_PROFILE}" \
LISTEN_ADDR="127.0.0.1:${SHARED_UNICODE_PORT}" \
PGRST_DB_URI="${DB_URI}" \
PGRST_DB_SCHEMAS=تست \
PGRST_DB_EXTRA_SEARCH_PATH=extensions \
PGRST_DB_ANON_ROLE=postgrest_test_anonymous \
ALLOWED_DB_ROLES="${ALLOWED_ROLES}" \
PGRST_DB_MAX_ROWS="${SHARED_FIXTURE_DB_MAX_ROWS}" \
PGRST_DB_PRE_REQUEST=test.switch_role \
PGRST_DB_TX_END=rollback-allow-override \
TENANT_GUARD_SQL= \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >"${UNICODE_APP_LOG}" 2>&1 &
shared_unicode_pid=$!

for _ in $(seq 1 120); do
  if curl -fsS "http://127.0.0.1:${SHARED_UNICODE_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${SHARED_UNICODE_PORT}/health" >/dev/null

cat >"${UNICODE_NATIVE_CONF}" <<EOF
db-uri = "${DB_URI}"
db-schemas = "تست"
db-extra-search-path = "extensions"
db-anon-role = "postgrest_test_anonymous"
db-pre-request = "test.switch_role"
db-tx-end = "rollback-allow-override"
server-port = ${NATIVE_UNICODE_PORT}
EOF

docker run -d --name "${NATIVE_UNICODE_CONTAINER}" --network host \
  -e LANG=C.UTF-8 \
  -e LC_ALL=C.UTF-8 \
  -v "${UNICODE_NATIVE_CONF}:/etc/postgrest-unicode.conf:ro" \
  "${POSTGREST_IMAGE}" \
  postgrest /etc/postgrest-unicode.conf >/dev/null

for _ in $(seq 1 120); do
  if curl -sS "http://127.0.0.1:${NATIVE_UNICODE_PORT}/" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
if ! curl -sS "http://127.0.0.1:${NATIVE_UNICODE_PORT}/" >/dev/null; then
  docker logs "${NATIVE_UNICODE_CONTAINER}" >&2 || true
  exit 1
fi

AUTH_REQUIRED=true \
POSTGREST_COMPAT_PROFILE="${POSTGREST_COMPAT_PROFILE}" \
SHARED_JWT_MASTER_SECRET=dummy \
PGRST_JWT_JWKS="${ASYM_JWK}" \
LISTEN_ADDR="127.0.0.1:${SHARED_ASYM_PORT}" \
PGRST_DB_URI="${DB_URI}" \
PGRST_DB_SCHEMAS=test \
PGRST_DB_EXTRA_SEARCH_PATH=extensions \
PGRST_DB_ANON_ROLE=postgrest_test_anonymous \
ALLOWED_DB_ROLES="${ALLOWED_ROLES}" \
PGRST_DB_MAX_ROWS="${SHARED_FIXTURE_DB_MAX_ROWS}" \
PGRST_DB_PRE_REQUEST=test.switch_role \
PGRST_DB_TX_END=rollback-allow-override \
TENANT_GUARD_SQL= \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >"${ASYM_APP_LOG}" 2>&1 &
shared_asym_pid=$!

for _ in $(seq 1 120); do
  if curl -fsS "http://127.0.0.1:${SHARED_ASYM_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${SHARED_ASYM_PORT}/health" >/dev/null

psql "postgres://postgres:postgres@127.0.0.1:${PG_PORT}/${DB_NAME}" -v ON_ERROR_STOP=1 -q -o /dev/null <<'SQL'
create or replace function test.load_safeupdate() returns void language plpgsql as $$ begin end; $$;
SQL

AUTH_REQUIRED=false \
POSTGREST_COMPAT_PROFILE="${POSTGREST_COMPAT_PROFILE}" \
LISTEN_ADDR="127.0.0.1:${SHARED_SAFEUPDATE_PORT}" \
PGRST_DB_URI="${DB_URI}" \
PGRST_DB_SCHEMAS=test \
PGRST_DB_EXTRA_SEARCH_PATH=extensions \
PGRST_DB_ANON_ROLE=postgrest_test_anonymous \
ALLOWED_DB_ROLES="${ALLOWED_ROLES}" \
PGRST_DB_MAX_ROWS="${SHARED_FIXTURE_DB_MAX_ROWS}" \
PGRST_DB_PRE_REQUEST=test.load_safeupdate \
PGRST_DB_TX_END=rollback-allow-override \
TENANT_GUARD_SQL= \
SCHEMA_CACHE_TTL=30s \
"${BIN}" >"${SAFEUPDATE_APP_LOG}" 2>&1 &
shared_safeupdate_pid=$!

for _ in $(seq 1 120); do
  if curl -fsS "http://127.0.0.1:${SHARED_SAFEUPDATE_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS "http://127.0.0.1:${SHARED_SAFEUPDATE_PORT}/health" >/dev/null

if ! [[ "${UPSTREAM_SPEC_HTTP_DIFF_ONLY:-false}" =~ ^(1|true|yes)$ ]]; then
STRICT_BYTES="${STRICT_BYTES}" SHARED_PORT="${SHARED_PORT}" NATIVE_PORT="${NATIVE_PORT}" SHARED_AUTH_PORT="${SHARED_AUTH_PORT}" NATIVE_AUTH_PORT="${NATIVE_AUTH_PORT}" SHARED_NOANON_PORT="${SHARED_NOANON_PORT}" NATIVE_NOANON_PORT="${NATIVE_NOANON_PORT}" SHARED_UNICODE_PORT="${SHARED_UNICODE_PORT}" NATIVE_UNICODE_PORT="${NATIVE_UNICODE_PORT}" SHARED_ASYM_PORT="${SHARED_ASYM_PORT}" SHARED_SAFEUPDATE_PORT="${SHARED_SAFEUPDATE_PORT}" ASYM_TOKEN="${ASYM_TOKEN}" FIXTURE_JWT_SECRET="${FIXTURE_JWT_SECRET}" ARTIFACT_DIR="${ROOT}/tmp" python3 - <<'PY'
import json
import os
import concurrent.futures
import base64
import hashlib
import hmac
from pathlib import Path
import re
import sys
import urllib.error
import urllib.request

SHARED = f"http://127.0.0.1:{os.environ['SHARED_PORT']}/p/demo/rest/v1"
NATIVE = f"http://127.0.0.1:{os.environ['NATIVE_PORT']}"
SHARED_AUTH = f"http://127.0.0.1:{os.environ['SHARED_AUTH_PORT']}/p/demo/rest/v1"
NATIVE_AUTH = f"http://127.0.0.1:{os.environ['NATIVE_AUTH_PORT']}"
SHARED_NOANON = f"http://127.0.0.1:{os.environ['SHARED_NOANON_PORT']}/p/demo/rest/v1"
NATIVE_NOANON = f"http://127.0.0.1:{os.environ['NATIVE_NOANON_PORT']}"
SHARED_UNICODE = f"http://127.0.0.1:{os.environ['SHARED_UNICODE_PORT']}/p/demo/rest/v1"
NATIVE_UNICODE = f"http://127.0.0.1:{os.environ['NATIVE_UNICODE_PORT']}"
SHARED_ASYM = f"http://127.0.0.1:{os.environ['SHARED_ASYM_PORT']}/p/demo/rest/v1"
SHARED_SAFEUPDATE = f"http://127.0.0.1:{os.environ['SHARED_SAFEUPDATE_PORT']}/p/demo/rest/v1"
ASYM_TOKEN = os.environ["ASYM_TOKEN"]
FIXTURE_JWT_SECRET = os.environ["FIXTURE_JWT_SECRET"]
STRICT_BYTES = os.environ.get("STRICT_BYTES", "false").lower() in ("1", "true", "yes")
ARTIFACT_DIR = Path(os.environ["ARTIFACT_DIR"])

def b64url(raw):
    return base64.urlsafe_b64encode(raw).rstrip(b"=").decode()

def mint_hs256(claims):
    header = b64url(b'{"alg":"HS256","typ":"JWT"}')
    payload = b64url(json.dumps(claims, separators=(",", ":")).encode())
    signing_input = f"{header}.{payload}".encode()
    sig = hmac.new(FIXTURE_JWT_SECRET.encode(), signing_input, hashlib.sha256).digest()
    return f"{header}.{payload}.{b64url(sig)}"

def request(base, method, path, headers=None, body=None):
    data = None
    if body is not None:
        data = body.encode()
    req = urllib.request.Request(base + path, data=data, headers=headers or {}, method=method)
    try:
        with urllib.request.urlopen(req, timeout=15) as resp:
            status = resp.status
            headers_out = {k.lower(): v for k, v in resp.headers.items()}
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        status = exc.code
        headers_out = {k.lower(): v for k, v in exc.headers.items()}
        raw = exc.read()
    try:
        parsed = json.loads(raw.decode()) if raw else None
    except Exception:
        parsed = raw.decode(errors="replace")
    return {"status": status, "headers": headers_out, "raw": raw, "parsed": parsed}

def comparable_headers(resp):
    keep = {}
    for name in ("content-range", "range-unit", "preference-applied", "content-type"):
        value = resp["headers"].get(name)
        if value:
            keep[name] = value
    return keep

def selected_headers(resp, names):
    return {name: resp["headers"].get(name, "") for name in names}

def has_server_timing(resp, metric):
    header = resp["headers"].get("server-timing", "")
    return re.search(rf"(?:^|,\s*){re.escape(metric)};dur=[0-9]+\.[0-9]+", header) is not None

def json_has_format(value, expected):
    if isinstance(value, dict):
        if value.get("format") == expected:
            return True
        return any(json_has_format(child, expected) for child in value.values())
    if isinstance(value, list):
        return any(json_has_format(child, expected) for child in value)
    return False

def normalize_plan(resp):
    parsed = resp["parsed"]
    if not isinstance(parsed, list):
        return parsed
    normalized = json.loads(json.dumps(parsed))
    def strip_costs(node):
        if isinstance(node, dict):
            for key in list(node.keys()):
                if key in ("Startup Cost", "Total Cost", "Plan Rows", "Plan Width", "Actual Startup Time", "Actual Total Time"):
                    node.pop(key, None)
                else:
                    strip_costs(node[key])
        elif isinstance(node, list):
            for item in node:
                strip_costs(item)
    strip_costs(normalized)
    return normalized

def summarize(value, limit=900):
    rendered = json.dumps(value, ensure_ascii=False, sort_keys=True)
    if len(rendered) <= limit:
        return value
    return rendered[:limit] + f"... <truncated {len(rendered) - limit} chars>"

cases = [
    ("query_eq", "GET", "/items?select=id&id=eq.5", {}, None, "json"),
    ("query_in_order", "GET", "/items?select=id&id=in.(1,3,5)&order=id.asc", {}, None, "json"),
    ("query_boolean_or", "GET", "/items?select=id&or=(id.eq.1,id.eq.2)&order=id.asc", {}, None, "json"),
    ("query_json_path", "GET", "/json_table?select=data->foo->>bar", {}, None, "json"),
    ("fts", "GET", "/tsearch?select=text_search_vector&text_search_vector=fts.impossible", {}, None, "json"),
    ("singular_object", "GET", "/items?id=eq.1", {"Accept": "application/vnd.pgrst.object+json"}, None, "json"),
    ("singular_missing", "GET", "/items?id=eq.-1", {"Accept": "application/vnd.pgrst.object+json"}, None, "json"),
    ("csv_read", "GET", "/items?select=id&order=id.asc&limit=2", {"Accept": "text/csv"}, None, "json"),
    ("to_one_embed", "GET", "/projects?select=id,name,clients(id,name)&order=id.asc&limit=3", {}, None, "json"),
    ("to_many_embed", "GET", "/clients?select=id,name,projects(id,name)&order=id.asc&projects.order=id.asc&limit=2", {}, None, "json"),
    ("to_many_embed_inner", "GET", "/clients?select=id,name,projects!inner(id,name)&projects.id=eq.1&order=id.asc", {}, None, "json"),
    ("computed_relationship", "GET", "/projects?select=id,computed_clients(id,name)&order=id.asc&limit=2", {}, None, "json"),
    ("spread_to_one", "GET", "/projects?select=id,...clients(client_name:name)&order=id.asc&limit=2", {}, None, "json"),
    ("embed_fk_name", "GET", "/projects?id=in.(1,3)&select=id,name,client(id,name)", {}, None, "json"),
    ("embed_fk_name_with_column", "GET", "/projects?id=in.(1,3)&select=id,name,client_id,client(id,name)", {}, None, "json"),
    ("embed_view_fk_grandparent", "GET", "/tasks?id=eq.1&select=id,name,projects_view!project(id,name,client(id,name))", {}, None, "json"),
    ("embed_composite_fk", "GET", "/unit_workdays?select=unit_id,day,fst_shift(car_id,schedule(name)),snd_shift(camera_id,schedule(name))", {}, None, "json"),
    ("embed_two_fks_same_table", "GET", "/orders?id=eq.1&select=id,name,billing(address),shipping(address)", {}, None, "json"),
    ("embed_unknown_fk_error", "GET", "/message?select=id,sender:person!space(name)&id=lt.4", {}, None, "error_json"),
    ("embed_parent_fk", "GET", "/comments?select=content,user(name)", {}, None, "json"),
    ("embed_two_parents_fk", "GET", "/articleStars?select=createdAt,article:articles(id),user(name)&limit=1", {}, None, "json"),
    ("embed_view_fk", "GET", "/message?select=id,body,sender:person_detail!message_sender_fkey(name,sent),recipient:person_detail!message_recipient_fkey(name,received)&id=lt.4&order=id", {}, None, "json"),
    ("embed_table_fk_children", "GET", "/clients?id=eq.1&select=id,projects:projects!client(id,tasks(id))", {}, None, "json"),
    ("embed_o2m_m2m_disamb_fk", "GET", "/sites?select=name,main_project(name)&site_id=eq.1", {}, None, "json"),
    ("embed_by_column", "GET", "/projects?id=in.(1,3)&select=id,name,client_id(id,name)", {}, None, "json"),
    ("embed_by_column_with_alias", "GET", "/projects?id=in.(1,3)&select=id,name,client_id,client:client_id(id,name)", {}, None, "json"),
    ("embed_view_column_grandparent", "GET", "/tasks?id=eq.1&select=id,name,project:projects_view!project_id(id,name,client:client_id(id,name))", {}, None, "json"),
    ("embed_table_column", "GET", "/message?select=id,body,sender:person!sender(name),recipient:person!recipient(name)&id=lt.4", {}, None, "json"),
    ("embed_uppercase_column", "GET", "/ghostBusters?select=escapeId(*)", {}, None, "json"),
    ("embed_two_columns_same_table", "GET", "/orders?id=eq.1&select=id,name,billing_address_id(id),shipping_address_id(id)", {}, None, "json"),
    ("embed_o2m_m2m_disamb_column", "GET", "/sites?select=name,main_project_id(name)&site_id=eq.1", {}, None, "json"),
    ("embed_view_same_base_col_1", "GET", "/i2459_simple_v1?select=*,i2459_simple_v2!t1_id1(*)", {}, None, "json"),
    ("embed_view_same_base_col_2", "GET", "/i2459_simple_v1?select=*,i2459_simple_v2!t1_id2(*)", {}, None, "json"),
    ("embed_junction_jobs", "GET", "/sites?select=*,big_projects!jobs(name)&site_id=in.(1,2)", {}, None, "json"),
    ("embed_junction_main_jobs", "GET", "/sites?select=*,big_projects!main_jobs(name)&site_id=in.(1,2)", {}, None, "json"),
    ("embed_column_and_fk_same_table", "GET", "/orders?id=eq.1&select=id,name,billing_address_id(id),shipping(id)", {}, None, "json"),
    ("embed_self_parent_recursive", "GET", "/family_tree?id=in.(3,4)&select=id,parent(id,name,parent(*))", {}, None, "json"),
    ("embed_self_children_recursive", "GET", "/family_tree?id=eq.1&select=id,name,children:family_tree!parent(id,name,children:family_tree!parent(id,name))", {}, None, "json"),
    ("embed_self_parent_then_children", "GET", "/family_tree?id=eq.2&select=id,name,parent(id,name,children:family_tree!parent(id,name))", {}, None, "json"),
    ("embed_self_view_parent_children", "GET", "/job?select=id,parent_id(*),children:job!parent_id(id,parent_id)", {}, None, "json"),
    ("embed_self_view_same_base_1", "GET", "/i2459_self_v1?select=*,parent(*),grandparent(*)", {}, None, "json"),
    ("embed_self_view_same_base_2", "GET", "/i2459_self_v2?select=*,parent(*),grandparent(*)", {}, None, "json"),
    ("embed_two_self_parent_fks", "GET", "/organizations?select=id,name,referee(id,name),auditor(id,name)&id=eq.3", {}, None, "json"),
    ("embed_two_self_children_referee", "GET", "/organizations?select=id,name,refereeds:organizations!referee(id,name)&id=eq.1", {}, None, "json"),
    ("embed_two_self_children_auditor", "GET", "/organizations?select=id,name,auditees:organizations!auditor(id,name)&id=eq.2", {}, None, "json"),
    ("embed_two_self_nested_manager", "GET", "/organizations?select=name,manager(name),referee(name,manager(name),auditor(name,manager(name))),auditor(name,manager(name),referee(name,manager(name)))&id=eq.5", {}, None, "json"),
    ("embed_internal_junction_screens", "GET", "/screens?select=labels(name)", {}, None, "json"),
    ("embed_internal_junction_actors", "GET", "/actors?select=*,films(*)", {}, None, "json"),
    ("embed_internal_junction_hidden_error", "GET", "/end_1?select=end_2(*)", {}, None, "error_json"),
    ("embed_internal_junction_homonym_error", "GET", "/schauspieler?select=filme(*)", {}, None, "error_json"),
    ("embed_col_target_self_parent", "GET", "/test?select=id,parent_id,parent:parent_id(id)", {}, None, "json"),
    ("embed_col_target_self_children", "GET", "/test?select=id,parent_id,childs:test(id)", {}, None, "json"),
    ("embed_view_explicit_series", "GET", "/adaptation_notifications?select=id,status,series(*)", {}, None, "json"),
    ("embed_view_explicit_series_popularity", "GET", "/adaptation_notifications?select=id,status,series_popularity(*)", {}, None, "json"),
    ("embed_table_and_view_same_col", "GET", "/message?select=id,body,sender(id,name)&id=eq.5", {}, None, "json"),
    ("embed_table_and_view_same_composite_fk", "GET", "/activities?select=fst_shift(*)", {}, None, "json"),
    ("embed_hidden_fks_not_exposed", "GET", "/va?select=vb(*)", {}, None, "json"),
    ("related_order_many_to_one", "GET", "/projects?select=id,clients(name)&order=clients(name).nullsfirst", {}, None, "json"),
    ("related_order_alias", "GET", "/projects?select=id,client:clients(name)&order=client(name).asc", {}, None, "json"),
    ("related_order_computed_to_one", "GET", "/videogames?select=id,computed_designers(id)&order=computed_designers(id).desc", {}, None, "json"),
    ("related_order_one_to_one_jsonb_asc", "GET", "/trash?select=id,trash_details(id,jsonb_col)&order=trash_details(jsonb_col->key).asc", {}, None, "json"),
    ("related_order_one_to_one_jsonb_desc", "GET", "/trash?select=id,trash_details(id,jsonb_col)&order=trash_details(jsonb_col->key).desc", {}, None, "json"),
    ("related_order_embedded_desc", "GET", "/users?select=name,tasks(id,name,projects(id,name))&tasks.order=projects(id).desc&limit=1", {}, None, "json"),
    ("related_order_embedded_desc_name", "GET", "/users?select=name,tasks(id,name,projects(id,name))&tasks.order=projects(id).desc,name&limit=1", {}, None, "json"),
    ("related_order_embedded_asc", "GET", "/users?select=name,tasks(id,name,projects(id,name))&tasks.order=projects(id).asc&limit=1", {}, None, "json"),
    ("related_order_error_to_many", "GET", "/clients?select=*,projects(*)&order=projects(id)", {}, None, "error_json"),
    ("related_order_error_alias_to_many", "GET", "/clients?select=*,pros:projects(*)&order=pros(id)", {}, None, "error_json"),
    ("related_order_error_computed_to_many", "GET", "/designers?select=id,computed_videogames(id)&order=computed_videogames(id).desc", {}, None, "error_json"),
    ("related_order_error_not_embedded", "GET", "/projects?select=id,clients(name)&order=clientsx(name).nullsfirst", {}, None, "error_json"),
    ("related_null_many_to_one_not", "GET", "/projects?select=name,clients()&clients=not.is.null", {}, None, "json"),
    ("related_null_many_to_one_is", "GET", "/projects?select=name,clients()&clients=is.null", {}, None, "json"),
    ("related_null_computed_is", "GET", "/projects?select=name,computed_clients()&computed_clients=is.null", {}, None, "json"),
    ("related_null_one_to_many_not", "GET", "/entities?select=name,child_entities()&child_entities=not.is.null", {}, None, "json"),
    ("related_null_one_to_many_is", "GET", "/entities?select=name,child_entities()&child_entities=is.null", {}, None, "json"),
    ("related_null_one_to_many_alias_is", "GET", "/entities?select=name,childs:child_entities()&childs=is.null", {}, None, "json"),
    ("related_null_many_to_many_not", "GET", "/users?select=name,tasks()&tasks.id=eq.1&tasks=not.is.null", {}, None, "json"),
    ("related_null_many_to_many_is", "GET", "/users?select=name,tasks()&tasks.id=eq.1&tasks=is.null", {}, None, "json"),
    ("related_null_nested_embeds", "GET", "/entities?select=name,child_entities(name,grandchild_entities())&child_entities.grandchild_entities=not.is.null&child_entities=not.is.null", {}, None, "json"),
    ("related_or_across_embeds", "GET", "/client?select=*,clientinfo(),contact()&clientinfo.other=ilike.*main*&contact.name=ilike.*tabby*&or=(clientinfo.not.is.null,contact.not.is.null)", {}, None, "json"),
    ("related_column_hint_filter", "GET", "/projects?select=name,client_id,client:client_id(name)&client_id=eq.2", {}, None, "json"),
    ("related_disambiguation_column_filter", "GET", "/user_friend?select=*,user1(*)&user1=eq.a02fb934-3a4d-469b-a6b6-4fcd88b973cf", {}, None, "json"),
    ("related_same_name_filter", "GET", "/tournaments?select=*,status(*)&status=eq.3", {}, None, "json"),
    ("related_null_whole_row_not", "GET", "/table_b?select=name,table_a(name)&table_a=not.is.null", {}, None, "json"),
    ("related_null_whole_row_is", "GET", "/table_b?select=name,table_a()&table_a=is.null", {}, None, "json"),
    ("related_null_count_exact_not", "GET", "/projects?select=name,clients(name)&clients=not.is.null", {"Prefer": "count=exact"}, None, "json"),
    ("related_null_count_exact_is", "GET", "/projects?select=name,clients()&clients=is.null", {"Prefer": "count=exact"}, None, "json"),
    ("related_or_count_exact", "GET", "/client?select=*,clientinfo(),contact()&clientinfo.other=ilike.*main*&contact.name=ilike.*tabby*&or=(clientinfo.not.is.null,contact.not.is.null)", {"Prefer": "count=exact"}, None, "json"),
    ("related_null_count_planned_not", "GET", "/projects?select=name,clients(name)&clients=not.is.null", {"Prefer": "count=planned"}, None, "json"),
    ("related_null_count_planned_is", "GET", "/projects?select=name,clients()&clients=is.null", {"Prefer": "count=planned"}, None, "json"),
    ("related_or_count_planned", "GET", "/client?select=*,clientinfo(),contact()&clientinfo.other=ilike.*main*&contact.name=ilike.*tabby*&or=(clientinfo.not.is.null,contact.not.is.null)", {"Prefer": "count=planned"}, None, "json"),
    ("related_null_count_estimated_not", "GET", "/projects?select=name,clients(name)&clients=not.is.null", {"Prefer": "count=estimated"}, None, "json"),
    ("related_null_count_estimated_is", "GET", "/projects?select=name,clients()&clients=is.null", {"Prefer": "count=estimated"}, None, "json"),
    ("related_or_count_estimated", "GET", "/client?select=*,clientinfo(),contact()&clientinfo.other=ilike.*main*&contact.name=ilike.*tabby*&or=(clientinfo.not.is.null,contact.not.is.null)", {"Prefer": "count=estimated"}, None, "json"),
    ("postgis_geojson_relation", "GET", "/shops", {"Accept": "application/geo+json"}, None, "json"),
    ("postgis_geojson_missing", "GET", "/projects", {"Accept": "application/geo+json"}, None, "json"),
    ("postgis_geojson_empty", "GET", "/shops?id=gt.3", {"Accept": "application/geo+json"}, None, "json"),
    ("postgis_geojson_select", "GET", "/shops?select=id,shop_geom&id=eq.1", {"Accept": "application/geo+json"}, None, "json"),
    ("postgis_geojson_embed", "GET", "/shops?select=*,shop_bles(*)&id=eq.1", {"Accept": "application/geo+json"}, None, "json"),
    ("postgis_geojson_rpc", "GET", "/rpc/get_shop?id=1", {"Accept": "application/geo+json"}, None, "json"),
    ("postgis_geojson_post", "POST", "/shops", {"Accept": "application/geo+json", "Prefer": "return=representation", "Content-Type": "application/json"}, '{"id":4,"address":"1354 Massachusetts Ave","shop_geom":"SRID=4326;POINT(-71.11834 42.373238)"}', "json"),
    ("rpc_set", "GET", "/rpc/getitemrange?min=2&max=4&select=id&order=id.asc", {}, None, "json"),
    ("rpc_scalar", "GET", "/rpc/add_them?a=3&b=4", {}, None, "json"),
    ("no_superuser_is_superuser", "GET", "/rpc/is_superuser", {}, None, "json"),
    ("rpc_post_json", "POST", "/rpc/add_them", {"Content-Type": "application/json"}, '{"a":3,"b":4}', "json"),
    ("rpc_post_form", "POST", "/rpc/add_them", {"Content-Type": "application/x-www-form-urlencoded"}, "a=3&b=4", "json"),
    ("insert_return_representation", "POST", "/items?select=id", {"Content-Type": "application/json", "Prefer": "return=representation"}, '{"id":999999}', "json"),
    ("invalid_payload_error", "POST", "/items", {"Content-Type": "application/json"}, '{"id":', "json"),
    ("pgsafe_disabled_update", "PATCH", "/unsafe_update_items", {"Content-Type": "application/json"}, '{"name":"updated-item"}', "headers"),
    ("pgsafe_disabled_delete", "DELETE", "/unsafe_delete_items", {}, None, "headers"),
    ("range_header", "GET", "/items?select=id&order=id.asc", {"Range-Unit": "items", "Range": "0-1"}, None, "json"),
    ("head_count", "HEAD", "/items?select=id", {"Prefer": "count=exact"}, None, "headers"),
    ("options_relation", "OPTIONS", "/items", {}, None, "headers"),
    ("cors_preflight", "OPTIONS", "/", {"Accept": "*/*", "Origin": "http://example.com", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "Foo,Bar"}, None, "cors_preflight"),
    ("cors_get_expose", "GET", "/items?select=id&limit=1", {"Origin": "http://example.com"}, None, "cors_expose"),
    ("cors_options_no_origin_json", "OPTIONS", "/items", {"Accept": "application/json"}, None, "cors_allow_origin"),
    ("cors_options_no_origin_geojson", "OPTIONS", "/shops", {"Accept": "application/geo+json"}, None, "cors_allow_origin"),
    ("observability_head_root", "HEAD", "/", {"X-Request-Id": "1"}, None, "trace_header"),
    ("observability_head_relation", "HEAD", "/projects", {"X-Request-Id": "2"}, None, "trace_header"),
    ("observability_head_rpc", "HEAD", "/rpc/add_them?a=2&b=4", {"X-Request-Id": "3"}, None, "trace_header"),
    ("server_timing_get", "GET", "/items?select=id&id=eq.1", {}, None, "server_timing"),
    ("server_timing_options", "OPTIONS", "/items", {}, None, "server_timing"),
    ("openapi_canonical", "GET", "/", {"Accept": "application/openapi+json"}, None, "json"),
    ("plan_json", "GET", "/projects?id=in.(1,2,3)", {"Accept": "application/vnd.pgrst.plan+json"}, None, "plan"),
]

AUTHOR_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJyb2xlIjoicG9zdGdyZXN0X3Rlc3RfYXV0aG9yIn0.Xod-F15qsGL0WhdOCr2j3DdKuTw9QJERVgoFD3vGaWA"
AUTHOR_ID_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJyb2xlIjoicG9zdGdyZXN0X3Rlc3RfYXV0aG9yIiwiaWQiOiJqZG9lIn0.B-lReuGNDwAlU1GOC476MlO0vAt9JNoHIlxg2vwMaO0"
AUTHOR_EXTRA_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJyb2xlIjoicG9zdGdyZXN0X3Rlc3RfYXV0aG9yIiwiaWQiOiJqZG9lIiwia2V5MSI6InZhbHVlMSIsImtleTIiOiJ2YWx1ZTIiLCJrZXkzIjoidmFsdWUzIiwiYSI6MSwiYiI6MiwiYyI6M30.b0eglDKYEmGi-hCvD-ddSqFl7vnDO5qkUaviaHXm3es"
BIG_CLAIMS_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJmdW4iLCJqdGkiOiJmb28iLCJuYmYiOjEzMDA4MTkzODAsImV4cCI6OTk5OTk5OTk5OSwiaHR0cDovL3Bvc3RncmVzdC5jb20vZm9vIjp0cnVlLCJpc3MiOiJqb2UiLCJyb2xlIjoicG9zdGdyZXN0X3Rlc3RfYXV0aG9yIiwiaWF0IjoxMzAwODE5MzgwfQ.V5fEpXfpb7feqwVqlcDleFdKu86bdwU2cBRT4fcMhXg"
EMPTY_CLAIMS_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.e30.CUIP5V9thWsGGFsFyGijSZf1fJMfarLHI9CEJL-TGNk"
NO_ROLE_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpZCI6Impkb2UifQ.RVlZDaSyKbFPvxUf3V_NQXybfRB4dlBIkAUQXVXLUAI"
SWITCH_ID1_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpZCI6MX0.gKw7qI50i9hMrSJW8BlTpdMEVmMXJYxlAqueGqpa_mE"
SWITCH_ID2_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpZCI6Mn0.nwzjMI0YLvVGJQTeoCPEBsK983b__gxdpLXisBNaO2A"
SWITCH_ID3_TOKEN = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpZCI6M30.OGxEJAf60NKZiTn-tIb2jy4rqKs_ZruLGWZ40TjrJsM"
INVALID_TOKEN = "ey9zdGdyZXN0X3Rlc3RfYXV0aG9yIiwiaWQiOiJqZG9lIn0.y4vZuu1dDdwAl0-S00MCRWRYMlJ5YAMSir6Es6WtWx0"
invalid_exp_token = mint_hs256({"exp": "invalid", "role": "postgrest_test_author"})
invalid_nbf_token = mint_hs256({"nbf": "invalid", "role": "postgrest_test_author"})
invalid_iat_token = mint_hs256({"iat": "invalid", "role": "postgrest_test_author"})
invalid_aud_object_token = mint_hs256({"aud": {"invalid": "value"}, "role": "postgrest_test_author"})
invalid_aud_array_token = mint_hs256({"aud": [{"invalid": "value"}, "test"], "role": "postgrest_test_author"})
valid_unexpired_token = mint_hs256({"exp": 9999999999, "role": "postgrest_test_author", "id": "jdoe"})
valid_expired_token = mint_hs256({"exp": 1446678149, "role": "postgrest_test_author", "id": "jdoe"})
json_headers = {"Content-Type": "application/json"}
object_json_headers = {"Accept": "application/vnd.pgrst.object+json", "Content-Type": "application/json"}
auth_cases = [
    ("auth_anonymous_table_denied", "GET", "/authors_only", {}, None, "auth_error"),
    ("auth_author_private_table_denied", "GET", "/private_table", {"Authorization": "Bearer " + AUTHOR_TOKEN}, None, "json"),
    ("auth_anonymous_function_denied", "POST", "/rpc/privileged_hello", json_headers, '{"name":"anonymous"}', "auth_error"),
    ("auth_author_function_allowed", "POST", "/rpc/privileged_hello", {"Authorization": "Bearer " + AUTHOR_TOKEN, "Content-Type": "application/json"}, '{"name":"jdoe"}', "json"),
    ("auth_login_returns_jwt", "POST", "/rpc/login", object_json_headers, '{"id":"jdoe","pass":"1234"}', "json"),
    ("auth_jwt_test_returns_jwt", "POST", "/rpc/jwt_test", object_json_headers, "{}", "json"),
    ("auth_reveal_big_jwt", "POST", "/rpc/reveal_big_jwt", {"Authorization": "Bearer " + BIG_CLAIMS_TOKEN, "Content-Type": "application/json"}, "{}", "json"),
    ("auth_author_can_read", "GET", "/authors_only", {"Authorization": "Bearer " + AUTHOR_ID_TOKEN}, None, "json"),
    ("auth_extra_fields", "GET", "/authors_only", {"Authorization": "Bearer " + AUTHOR_EXTRA_TOKEN}, None, "json"),
    ("auth_unexpired_token", "GET", "/authors_only", {"Authorization": "Bearer " + valid_unexpired_token}, None, "json"),
    ("auth_empty_claims", "GET", "/authors_only", {"Authorization": "Bearer " + EMPTY_CLAIMS_TOKEN}, None, "auth_error"),
    ("auth_no_role_claim", "GET", "/authors_only", {"Authorization": "Bearer " + NO_ROLE_TOKEN}, None, "auth_error"),
    ("auth_pre_request_switch_author", "POST", "/rpc/get_current_user", {"Authorization": "Bearer " + SWITCH_ID1_TOKEN, "Content-Type": "application/json"}, "{}", "json"),
    ("auth_pre_request_switch_default", "POST", "/rpc/get_current_user", {"Authorization": "Bearer " + SWITCH_ID2_TOKEN, "Content-Type": "application/json"}, "{}", "json"),
    ("auth_pre_request_switch_error", "POST", "/rpc/get_current_user", {"Authorization": "Bearer " + SWITCH_ID3_TOKEN, "Content-Type": "application/json"}, "{}", "json"),
    ("auth_bearer_lowercase", "GET", "/authors_only", {"Authorization": "bearer " + AUTHOR_ID_TOKEN}, None, "json"),
]
noanon_cases = [
    ("noanon_author", "GET", "/authors_only", {"Authorization": "Bearer " + AUTHOR_TOKEN}, None, "json"),
    ("noanon_missing_auth", "GET", "/items", {}, None, "auth_error"),
]
unicode_relation = "/%D9%85%D9%88%D8%A7%D8%B1%D8%AF"
unicode_cases = [
    ("unicode_read_empty", "GET", unicode_relation, {}, None, "json"),
    ("unicode_insert_return", "POST", unicode_relation, {"Content-Type": "application/json", "Prefer": "tx=commit, return=representation"}, '{"هویت":1}', "json"),
    ("unicode_read_inserted", "GET", unicode_relation, {}, None, "json"),
    ("unicode_delete", "DELETE", unicode_relation, {"Prefer": "tx=commit"}, None, "empty"),
]
shared_expectation_cases = [
    ("auth_asymmetric_jwk", SHARED_ASYM, "GET", "/authors_only", {"Authorization": "Bearer " + ASYM_TOKEN}, None, {"status": 200}),
    ("auth_expired_token_source", SHARED_AUTH, "GET", "/authors_only", {"Authorization": "Bearer " + valid_expired_token}, None, {"status": 401, "code": "PGRST303", "message": "JWT expired", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST303"}),
    ("auth_empty_bearer_source", SHARED_AUTH, "GET", "/authors_only", {"Authorization": "Bearer "}, None, {"status": 401, "code": "PGRST301", "message": "Empty JWT is sent in Authorization header", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST301", "www_authenticate": "Bearer error=\"invalid_token\", error_description=\"Empty JWT is sent in Authorization header\""}),
    ("auth_invalid_exp_type_source", SHARED_AUTH, "GET", "/authors_only", {"Authorization": "Bearer " + invalid_exp_token}, None, {"status": 401, "code": "PGRST303", "message": "The JWT 'exp' claim must be a number", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST303"}),
    ("auth_invalid_nbf_type_source", SHARED_AUTH, "GET", "/authors_only", {"Authorization": "Bearer " + invalid_nbf_token}, None, {"status": 401, "code": "PGRST303", "message": "The JWT 'nbf' claim must be a number", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST303"}),
    ("auth_invalid_iat_type_source", SHARED_AUTH, "GET", "/authors_only", {"Authorization": "Bearer " + invalid_iat_token}, None, {"status": 401, "code": "PGRST303", "message": "The JWT 'iat' claim must be a number", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST303"}),
    ("auth_invalid_aud_object_source", SHARED_AUTH, "GET", "/authors_only", {"Authorization": "Bearer " + invalid_aud_object_token}, None, {"status": 401, "code": "PGRST303", "message": "The JWT 'aud' claim must be a string or an array of strings", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST303"}),
    ("auth_invalid_aud_array_source", SHARED_AUTH, "GET", "/authors_only", {"Authorization": "Bearer " + invalid_aud_array_token}, None, {"status": 401, "code": "PGRST303", "message": "The JWT 'aud' claim must be a string or an array of strings", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST303"}),
    ("pgsafe_enabled_update_reject", SHARED_SAFEUPDATE, "PATCH", "/safe_update_items", {"Content-Type": "application/json", "Prefer": "count=exact"}, '{"name":"New name"}', {"status": 400, "code": "21000", "message": "UPDATE requires a WHERE clause", "details": None, "hint": None, "proxy_status": "PostgREST; error=21000"}),
    ("pgsafe_enabled_update_filtered", SHARED_SAFEUPDATE, "PATCH", "/safe_update_items?id=gt.0", {"Content-Type": "application/json"}, '{"name":"updated-item"}', {"status": 204}),
    ("pgsafe_enabled_delete_reject", SHARED_SAFEUPDATE, "DELETE", "/safe_delete_items", {}, None, {"status": 400, "code": "21000", "message": "DELETE requires a WHERE clause", "details": None, "hint": None, "proxy_status": "PostgREST; error=21000"}),
    ("pgsafe_enabled_delete_filtered", SHARED_SAFEUPDATE, "DELETE", "/safe_delete_items?id=gt.0", {}, None, {"status": 204}),
    ("error_bad_subquery", SHARED, "GET", "/bad_subquery", {}, None, {"status": 500, "code": "21000", "message": "more than one row returned by a subquery used as an expression", "details": None, "hint": None, "proxy_status": "PostgREST; error=21000"}),
    ("error_stack_depth", SHARED, "POST", "/infinite_inserts", {"Content-Type": "application/json"}, '{"id":3,"name":"qwer"}', {"status": 500, "code": "54001", "message": "stack depth limit exceeded", "details": None, "hint": "Increase the configuration parameter \"max_stack_depth\" (currently 2048kB), after ensuring the platform's stack depth limit is adequate.", "proxy_status": "PostgREST; error=54001"}),
    ("error_invalid_nested_path", SHARED, "GET", "/invalid/nested/paths", {}, None, {"status": 404, "code": "PGRST125", "message": "Invalid path specified in request URL", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST125"}),
    ("error_table_missing_no_hint", SHARED, "GET", "/non_existent_table", {}, None, {"status": 404, "code": "PGRST205", "message": "Could not find the table 'test.non_existent_table' in the schema cache", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST205"}),
    ("error_table_hint_projectx", SHARED, "GET", "/projectx", {}, None, {"status": 404, "code": "PGRST205", "message": "Could not find the table 'test.projectx' in the schema cache", "details": None, "hint": "Perhaps you meant the table 'test.projects'", "proxy_status": "PostgREST; error=PGRST205"}),
    ("error_table_hint_projecxx", SHARED, "GET", "/projecxx", {}, None, {"status": 404, "code": "PGRST205", "message": "Could not find the table 'test.projecxx' in the schema cache", "details": None, "hint": "Perhaps you meant the table 'test.projects'", "proxy_status": "PostgREST; error=PGRST205"}),
    ("error_table_hint_projxxxx", SHARED, "GET", "/projxxxx", {}, None, {"status": 404, "code": "PGRST205", "message": "Could not find the table 'test.projxxxx' in the schema cache", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST205"}),
    ("error_raise_pt402", SHARED, "GET", "/rpc/raise_pt402", {}, None, {"status": 402, "code": "PT402", "message": "Payment Required", "details": "Quota exceeded", "hint": "Upgrade your plan", "proxy_status": "PostgREST; error=PT402"}),
    ("error_raise_sqlstate_pgrst", SHARED, "GET", "/rpc/raise_sqlstate_test1", {}, None, {"status": 332, "code": "123", "message": "ABC", "details": "DEF", "hint": "XYZ", "proxy_status": "PostgREST; error=123"}),
    ("noanon_invalid_jwt", SHARED_NOANON, "GET", "/authors_only", {"Authorization": "Bearer " + INVALID_TOKEN}, None, {"status": 401, "code": "PGRST301", "message": "Expected 3 parts in JWT; got 2", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST301", "www_authenticate": "Bearer error=\"invalid_token\", error_description=\"Expected 3 parts in JWT; got 2\""}),
]
concurrent_expectation_cases = [
    ("concurrent_fakefake_pgrst205", SHARED, 10, "GET", "/fakefake", {}, None, {"status": 404, "code": "PGRST205", "message": "Could not find the table 'test.fakefake' in the schema cache", "details": None, "hint": None, "proxy_status": "PostgREST; error=PGRST205"}),
]

failed = []
for name, method, path, headers, body, mode in cases:
    shared = request(SHARED, method, path, headers, body)
    native = request(NATIVE, method, path, headers, body)
    if mode == "headers":
        ok = shared["status"] == native["status"] and comparable_headers(shared) == comparable_headers(native)
    elif mode == "cors_preflight":
        names = ("access-control-allow-origin", "access-control-allow-methods", "access-control-allow-headers", "access-control-max-age")
        ok = (
            shared["status"] == native["status"] and
            selected_headers(shared, names) == selected_headers(native, names) and
            shared["raw"] == native["raw"]
        )
    elif mode == "cors_expose":
        names = ("access-control-allow-origin", "access-control-expose-headers")
        ok = (
            shared["status"] == native["status"] and
            selected_headers(shared, names) == selected_headers(native, names) and
            shared["parsed"] == native["parsed"]
        )
    elif mode == "cors_allow_origin":
        names = ("access-control-allow-origin",)
        ok = (
            shared["status"] == native["status"] and
            selected_headers(shared, names) == selected_headers(native, names) and
            shared["raw"] == native["raw"]
        )
    elif mode == "trace_header":
        names = ("x-request-id",)
        ok = (
            shared["status"] == native["status"] and
            selected_headers(shared, names) == selected_headers(native, names) and
            shared["raw"] == native["raw"]
        )
    elif mode == "server_timing":
        want_metrics = ["jwt", "parse", "response"] if method == "OPTIONS" else ["jwt", "parse", "plan", "transaction", "response"]
        ok = (
            shared["status"] == native["status"] and
            comparable_headers(shared) == comparable_headers(native) and
            all(has_server_timing(shared, metric) for metric in want_metrics) and
            all(has_server_timing(native, metric) for metric in want_metrics)
        )
        if method != "OPTIONS":
            ok = ok and shared["parsed"] == native["parsed"]
    elif mode == "plan":
        ok = (
            shared["status"] == native["status"] and
            comparable_headers(shared).get("content-type") == comparable_headers(native).get("content-type") and
            normalize_plan(shared) == normalize_plan(native)
        )
        if STRICT_BYTES:
            ok = ok and shared["raw"] == native["raw"]
    elif name == "singular_missing":
        names = ("content-type",)
        ok = (
            shared["status"] == 406 and
            selected_headers(shared, names).get("content-type") == "application/json; charset=utf-8" and
            shared["parsed"] == {
                "details": "The result contains 0 rows",
                "message": "Cannot coerce the result to a single JSON object",
                "code": "PGRST116",
                "hint": None,
            }
        )
    elif name == "openapi_canonical":
        names = ("content-type",)
        body = shared["parsed"] if isinstance(shared["parsed"], dict) else {}
        ok = (
            shared["status"] == 200 and
            selected_headers(shared, names).get("content-type") == "application/openapi+json; charset=utf-8" and
            body.get("swagger") == "2.0" and
            body.get("basePath") == "/rest/v1" and
            isinstance(body.get("definitions"), dict) and
            isinstance(body.get("paths"), dict) and
            json_has_format(body, "int32")
        )
    elif mode == "error_json":
        names = ("content-type",)
        ok = (
            shared["status"] == native["status"] and
            selected_headers(shared, names) == selected_headers(native, names) and
            shared["parsed"] == native["parsed"]
        )
    else:
        ok = (
            shared["status"] == native["status"] and
            comparable_headers(shared) == comparable_headers(native) and
            shared["parsed"] == native["parsed"]
        )
        if STRICT_BYTES and name == "openapi_canonical":
            ok = ok and shared["raw"] == native["raw"]
    print(f"{name}: {'PASS' if ok else 'FAIL'}")
    if not ok:
        failed.append(name)
        (ARTIFACT_DIR / f"upstream-fixture-{name}.shared.raw").write_bytes(shared["raw"])
        (ARTIFACT_DIR / f"upstream-fixture-{name}.native.raw").write_bytes(native["raw"])
        print(json.dumps({
            "shared": {"status": shared["status"], "headers": {**comparable_headers(shared), **selected_headers(shared, ("proxy-status",))}, "body": summarize(shared["parsed"])},
            "native": {"status": native["status"], "headers": {**comparable_headers(native), **selected_headers(native, ("proxy-status",))}, "body": summarize(native["parsed"])},
        }, ensure_ascii=False, sort_keys=True, indent=2))

for name, method, path, headers, body, mode in auth_cases:
    shared = request(SHARED_AUTH, method, path, headers, body)
    native = request(NATIVE_AUTH, method, path, headers, body)
    if mode == "auth_error":
        names = ("www-authenticate", "content-type")
        ok = (
            shared["status"] == native["status"] and
            selected_headers(shared, names) == selected_headers(native, names) and
            shared["parsed"] == native["parsed"]
        )
    else:
        ok = (
            shared["status"] == native["status"] and
            comparable_headers(shared) == comparable_headers(native) and
            shared["parsed"] == native["parsed"]
        )
    print(f"{name}: {'PASS' if ok else 'FAIL'}")
    if not ok:
        failed.append(name)
        (ARTIFACT_DIR / f"upstream-fixture-{name}.shared.raw").write_bytes(shared["raw"])
        (ARTIFACT_DIR / f"upstream-fixture-{name}.native.raw").write_bytes(native["raw"])
        print(json.dumps({
            "shared": {"status": shared["status"], "headers": {**comparable_headers(shared), **selected_headers(shared, ("www-authenticate", "proxy-status"))}, "body": summarize(shared["parsed"])},
            "native": {"status": native["status"], "headers": {**comparable_headers(native), **selected_headers(native, ("www-authenticate", "proxy-status"))}, "body": summarize(native["parsed"])},
        }, ensure_ascii=False, sort_keys=True, indent=2))

for name, method, path, headers, body, mode in noanon_cases:
    shared = request(SHARED_NOANON, method, path, headers, body)
    native = request(NATIVE_NOANON, method, path, headers, body)
    if mode == "auth_error":
        names = ("www-authenticate", "content-type")
        ok = (
            shared["status"] == native["status"] and
            selected_headers(shared, names) == selected_headers(native, names) and
            shared["parsed"] == native["parsed"]
        )
    elif mode == "error_json":
        names = ("content-type",)
        ok = (
            shared["status"] == native["status"] and
            selected_headers(shared, names) == selected_headers(native, names) and
            shared["parsed"] == native["parsed"]
        )
    else:
        ok = (
            shared["status"] == native["status"] and
            comparable_headers(shared) == comparable_headers(native) and
            shared["parsed"] == native["parsed"]
        )
    print(f"{name}: {'PASS' if ok else 'FAIL'}")
    if not ok:
        failed.append(name)
        (ARTIFACT_DIR / f"upstream-fixture-{name}.shared.raw").write_bytes(shared["raw"])
        (ARTIFACT_DIR / f"upstream-fixture-{name}.native.raw").write_bytes(native["raw"])
        print(json.dumps({
            "shared": {"status": shared["status"], "headers": {**comparable_headers(shared), **selected_headers(shared, ("www-authenticate", "proxy-status"))}, "body": summarize(shared["parsed"])},
            "native": {"status": native["status"], "headers": {**comparable_headers(native), **selected_headers(native, ("www-authenticate", "proxy-status"))}, "body": summarize(native["parsed"])},
        }, ensure_ascii=False, sort_keys=True, indent=2))

for name, base, method, path, headers, body, expected in shared_expectation_cases:
    shared = request(base, method, path, headers, body)
    parsed = shared["parsed"] if isinstance(shared["parsed"], dict) else {}
    if set(expected.keys()) == {"status"}:
        ok = shared["status"] == expected["status"]
    elif "parsed" in expected:
        ok = shared["status"] == expected["status"] and shared["parsed"] == expected["parsed"]
    else:
        ok = (
            shared["status"] == expected["status"] and
            parsed.get("code") == expected["code"] and
            parsed.get("message") == expected["message"] and
            parsed.get("details") == expected["details"] and
            parsed.get("hint") == expected["hint"] and
            shared["headers"].get("proxy-status", "") == expected.get("proxy_status", "")
        )
    if "www_authenticate" in expected:
        ok = ok and shared["headers"].get("www-authenticate", "") == expected["www_authenticate"]
    print(f"{name}: {'PASS' if ok else 'FAIL'}")
    if not ok:
        failed.append(name)
        (ARTIFACT_DIR / f"upstream-fixture-{name}.shared.raw").write_bytes(shared["raw"])
        print(json.dumps({
            "expected": expected,
            "shared": {"status": shared["status"], "headers": {**comparable_headers(shared), **selected_headers(shared, ("www-authenticate", "proxy-status"))}, "body": summarize(shared["parsed"])},
        }, ensure_ascii=False, sort_keys=True, indent=2))

for name, base, count, method, path, headers, body, expected in concurrent_expectation_cases:
    with concurrent.futures.ThreadPoolExecutor(max_workers=count) as executor:
        responses = list(executor.map(lambda _: request(base, method, path, headers, body), range(count)))
    failures = []
    for index, shared in enumerate(responses, 1):
        parsed = shared["parsed"] if isinstance(shared["parsed"], dict) else {}
        ok = (
            shared["status"] == expected["status"] and
            parsed.get("code") == expected["code"] and
            parsed.get("message") == expected["message"] and
            parsed.get("details") == expected["details"] and
            parsed.get("hint") == expected["hint"] and
            shared["headers"].get("proxy-status", "") == expected.get("proxy_status", "")
        )
        if not ok:
            failures.append((index, shared))
    print(f"{name}: {'PASS' if not failures else 'FAIL'}")
    if failures:
        failed.append(name)
        for index, shared in failures[:3]:
            (ARTIFACT_DIR / f"upstream-fixture-{name}-{index}.shared.raw").write_bytes(shared["raw"])
        print(json.dumps({
            "expected": expected,
            "failures": [
                {"index": index, "shared": {"status": shared["status"], "headers": {**comparable_headers(shared), **selected_headers(shared, ("proxy-status",))}, "body": summarize(shared["parsed"])}}
                for index, shared in failures[:3]
            ],
        }, ensure_ascii=False, sort_keys=True, indent=2))

for name, method, path, headers, body, mode in unicode_cases:
    shared = request(SHARED_UNICODE, method, path, headers, body)
    native = request(NATIVE_UNICODE, method, path, headers, body)
    if mode == "empty":
        ok = (
            shared["status"] == native["status"] and
            comparable_headers(shared) == comparable_headers(native) and
            shared["raw"] == native["raw"]
        )
    else:
        ok = (
            shared["status"] == native["status"] and
            comparable_headers(shared) == comparable_headers(native) and
            shared["parsed"] == native["parsed"]
        )
    print(f"{name}: {'PASS' if ok else 'FAIL'}")
    if not ok:
        failed.append(name)
        (ARTIFACT_DIR / f"upstream-fixture-{name}.shared.raw").write_bytes(shared["raw"])
        (ARTIFACT_DIR / f"upstream-fixture-{name}.native.raw").write_bytes(native["raw"])
        print(json.dumps({
            "shared": {"status": shared["status"], "headers": comparable_headers(shared), "body": summarize(shared["parsed"])},
            "native": {"status": native["status"], "headers": comparable_headers(native), "body": summarize(native["parsed"])},
        }, ensure_ascii=False, sort_keys=True, indent=2))

if failed:
    print("failed upstream fixture conformance cases: " + ", ".join(failed), file=sys.stderr)
    sys.exit(1)
PY
fi

if [[ "${UPSTREAM_SPEC_HTTP_DIFF:-false}" =~ ^(1|true|yes)$ ]]; then
  POSTGREST_SOURCE_DIR="${POSTGREST_SOURCE_DIR}" \
  SHARED_PORT="${SHARED_PORT}" \
  NATIVE_PORT="${NATIVE_PORT}" \
  ARTIFACT_DIR="${ROOT}/tmp" \
  POSTGREST_COMPAT_PROFILE="${POSTGREST_COMPAT_PROFILE}" \
  UPSTREAM_SPEC_HTTP_DIFF_REPORT="${UPSTREAM_SPEC_HTTP_DIFF_REPORT:-upstream-spec-http-diff-report.json}" \
  python3 "${ROOT}/scripts/upstream-spec-http-diff.py"
fi

echo "upstream fixture conformance passed against ${POSTGREST_IMAGE} using ${POSTGREST_SOURCE_DIR}"
