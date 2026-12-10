#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE_URL="${BASE_URL:-}"
HEALTH_URL="${HEALTH_URL:-}"
AUTH_HEADER="${AUTH_HEADER:-}"
AUTH_BEARER="${AUTH_BEARER:-}"
APIKEY="${APIKEY:-}"
TIMEOUT="${TIMEOUT:-10}"
OUTPUT="${OUTPUT:-}"

if [[ -n "${OUTPUT}" ]]; then
  mkdir -p "$(dirname "${OUTPUT}")"
  : >"${OUTPUT}"
  exec > >(tee -a "${OUTPUT}") 2>&1
fi

if [[ -z "${BASE_URL}" ]]; then
  cat >&2 <<'EOF'
usage:
  BASE_URL=https://host/p/<project-ref>/rest/v1 \
  AUTH_BEARER=<jwt> \
  scripts/live-data-plane-regression.sh

Optional:
  HEALTH_URL    Health endpoint to probe before REST checks.
  AUTH_HEADER   Full auth header, for example "Authorization: Bearer ...".
  AUTH_BEARER   Bearer token used when AUTH_HEADER is not set.
  APIKEY        Optional Supabase apikey header.
  OUTPUT        Optional log path.

The target project must contain the shared-rest regression fixture:
projects, tasks, tags, task_tags, search_tasks(term), and sayhello(name).
The script is read-only: it only sends GET, HEAD, and OPTIONS requests.
EOF
  exit 2
fi

BASE_URL="${BASE_URL%/}"
workdir="$(mktemp -d)"
cleanup() {
  rm -rf "${workdir}"
}
trap cleanup EXIT

curl_headers=()
if [[ -n "${AUTH_HEADER}" ]]; then
  curl_headers+=(-H "${AUTH_HEADER}")
elif [[ -n "${AUTH_BEARER}" ]]; then
  curl_headers+=(-H "Authorization: Bearer ${AUTH_BEARER}")
fi
if [[ -n "${APIKEY}" ]]; then
  curl_headers+=(-H "apikey: ${APIKEY}")
fi

LAST_BODY=""
LAST_HEADERS=""
LAST_STATUS=""
case_no=0

run_request() {
  local name="$1"
  local method="$2"
  local url="$3"
  shift 3
  case_no=$((case_no + 1))
  LAST_BODY="${workdir}/${case_no}-${name}.body"
  LAST_HEADERS="${workdir}/${case_no}-${name}.headers"
  local curl_method=(-X "${method}")
  if [[ "${method}" == "HEAD" ]]; then
    curl_method=(-I)
  fi
  if ! LAST_STATUS="$(curl -sS --max-time "${TIMEOUT}" \
      -D "${LAST_HEADERS}" \
      -o "${LAST_BODY}" \
      -w '%{http_code}' \
      "${curl_method[@]}" \
      "${curl_headers[@]}" \
      "$@" \
      "${url}")"; then
    echo "${name}: curl failed" >&2
    return 1
  fi
}

expect_status() {
  local name="$1"
  local want="$2"
  if [[ "${LAST_STATUS}" != "${want}" ]]; then
    echo "${name}: expected HTTP ${want}, got ${LAST_STATUS}" >&2
    echo "body:" >&2
    cat "${LAST_BODY}" >&2 || true
    return 1
  fi
}

expect_status_one_of() {
  local name="$1"
  shift
  local status
  for status in "$@"; do
    if [[ "${LAST_STATUS}" == "${status}" ]]; then
      return 0
    fi
  done
  echo "${name}: unexpected HTTP ${LAST_STATUS}, wanted one of: $*" >&2
  echo "body:" >&2
  cat "${LAST_BODY}" >&2 || true
  return 1
}

assert_json() {
  local name="$1"
  local code="$2"
  BODY_PATH="${LAST_BODY}" CASE_NAME="${name}" python3 - <<PY
import json, os
name = os.environ["CASE_NAME"]
with open(os.environ["BODY_PATH"], "r", encoding="utf-8") as fh:
    data = json.load(fh)
${code}
print(f"{name}: PASS")
PY
}

if [[ -n "${HEALTH_URL}" ]]; then
  run_request health GET "${HEALTH_URL}"
  expect_status health 200
  grep -q '^ok' "${LAST_BODY}"
  echo "health: PASS"
fi

run_request openapi GET "${BASE_URL}/" -H "Accept: application/openapi+json"
expect_status openapi 200
assert_json openapi 'assert data.get("swagger") == "2.0", data
assert "paths" in data, data'

run_request options OPTIONS "${BASE_URL}/projects"
expect_status options 200
grep -qi '^Allow: .*GET' "${LAST_HEADERS}"
grep -qi '^Allow: .*HEAD' "${LAST_HEADERS}"
echo "options: PASS"

run_request head HEAD "${BASE_URL}/projects?select=id&limit=1"
expect_status_one_of head 200 206
grep -qi '^Content-Range:' "${LAST_HEADERS}"
echo "head: PASS"

run_request range GET "${BASE_URL}/tasks?select=id&order=id.asc" \
  -H "Range-Unit: items" \
  -H "Range: 0-0"
expect_status_one_of range 200 206
grep -qi '^Content-Range: 0-0/' "${LAST_HEADERS}"
assert_json range 'assert isinstance(data, list), data
assert len(data) == 1, data
assert data[0]["id"] == 10, data'

run_request embed_to_many GET "${BASE_URL}/projects?select=id,name,tasks(id,title)&id=eq.1&tasks.order=id.asc"
expect_status embed_to_many 200
assert_json embed_to_many 'assert data[0]["name"] == "core", data
assert [task["title"] for task in data[0]["tasks"]] == ["design", "build"], data'

run_request spread_to_many GET "${BASE_URL}/projects?select=id,name,...tasks(title)&id=eq.1&tasks.order=id.asc"
expect_status spread_to_many 200
assert_json spread_to_many 'assert data[0]["name"] == "core", data
assert data[0]["title"] == ["design", "build"], data'

run_request embed_to_one_m2m GET "${BASE_URL}/tasks?select=id,title,projects(id,name),tags(id,name)&id=eq.10"
expect_status embed_to_one_m2m 200
assert_json embed_to_one_m2m 'assert data[0]["projects"]["name"] == "core", data
assert [tag["name"] for tag in data[0]["tags"]] == ["api", "go"], data'

run_request json_path GET "${BASE_URL}/tasks?select=id,title,metadata-%3E%3Estatus&metadata-%3E%3Estatus=eq.open&order=id.asc"
expect_status json_path 200
assert_json json_path 'assert [row["id"] for row in data] == [10], data'

run_request aggregate GET "${BASE_URL}/tasks?select=project_id,count()&project_id=eq.1"
expect_status aggregate 200
assert_json aggregate 'assert len(data) == 1, data
assert data[0]["project_id"] == 1, data
assert str(data[0]["count"]) == "2", data'

run_request singular GET "${BASE_URL}/tasks?select=id,title,details&id=eq.10" \
  -H "Accept: application/vnd.pgrst.object+json"
expect_status singular 200
assert_json singular 'assert isinstance(data, dict), data
assert data["id"] == 10 and data["title"] == "design", data
assert "details" in data and data["details"] is None, data'

run_request null_stripped GET "${BASE_URL}/tasks?select=id,title,details&id=eq.10" \
  -H "Accept: application/vnd.pgrst.object+json;nulls=stripped"
expect_status null_stripped 200
assert_json null_stripped 'assert isinstance(data, dict), data
assert data["id"] == 10 and data["title"] == "design", data
assert "details" not in data, data'

run_request fts GET "${BASE_URL}/tasks?select=id,title&search_vector=fts(english).build"
expect_status fts 200
assert_json fts 'assert data == [{"id": 11, "title": "build"}], data'

run_request plan GET "${BASE_URL}/tasks?select=id,title&id=eq.10" \
  -H 'Accept: application/vnd.pgrst.plan+json; for="application/json"'
expect_status plan 200
assert_json plan 'assert isinstance(data, list), data
assert data and "Plan" in data[0], data'

run_request rpc_scalar GET "${BASE_URL}/rpc/sayhello?name=world"
expect_status rpc_scalar 200
assert_json rpc_scalar 'assert data == "Hello, world", data'

run_request rpc_embed GET "${BASE_URL}/rpc/search_tasks?term=build&select=id,title,projects(id,name)"
expect_status rpc_embed 200
assert_json rpc_embed 'assert data[0]["title"] == "build", data
assert data[0]["projects"]["name"] == "core", data'

run_request csv GET "${BASE_URL}/tasks?select=id,title&id=eq.10" -H "Accept: text/csv"
expect_status csv 200
CSV_PATH="${LAST_BODY}" python3 - <<'PY'
import os
body = open(os.environ["CSV_PATH"], "r", encoding="utf-8").read()
assert body == "id,title\n10,design", body
print("csv: PASS")
PY

echo "live data-plane regression passed for ${BASE_URL}"
