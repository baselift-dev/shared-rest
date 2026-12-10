#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUTPUT="${OUTPUT:-${ROOT}/tmp/platform-shared-rest-smoke.txt}"
KUBE_CONTEXT="${KUBE_CONTEXT:-}"
DATA_NAMESPACES="${DATA_NAMESPACES:-supabase-shard-001 supabase-shard-002 supabase-shard-003}"
SHARED_REST_DEPLOYMENT="${SHARED_REST_DEPLOYMENT:-shared-rest}"
SHARED_REST_PORT="${SHARED_REST_PORT:-3000}"
CURL_TIMEOUT="${CURL_TIMEOUT:-5}"

mkdir -p "${ROOT}/tmp"
: >"${OUTPUT}"

log() {
  echo "$*" | tee -a "${OUTPUT}"
}

kubectl_cmd() {
  if [[ -n "${KUBE_CONTEXT}" ]]; then
    kubectl --context "${KUBE_CONTEXT}" "$@"
  else
    kubectl "$@"
  fi
}

pick_free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

failures=0
port_forward_pids=()

cleanup() {
  local pid
  for pid in "${port_forward_pids[@]:-}"; do
    kill "${pid}" >/dev/null 2>&1 || true
    wait "${pid}" >/dev/null 2>&1 || true
  done
}
trap cleanup EXIT

fail() {
  failures=$((failures + 1))
  log "FAIL: $*"
}

require_tool() {
  local tool="$1"
  if ! command -v "${tool}" >/dev/null 2>&1; then
    fail "missing required tool: ${tool}"
    return 1
  fi
}

curl_expect_200() {
  local ns="$1"
  local name="$2"
  local url="$3"
  local body status
  body="$(mktemp)"
  if ! status="$(curl -sS --max-time "${CURL_TIMEOUT}" -o "${body}" -w '%{http_code}' "${url}")"; then
    rm -f "${body}"
    fail "${ns} ${name} curl failed: ${url}"
    return 0
  fi
  if [[ "${status}" != "200" ]]; then
    log "${ns} ${name} body:"
    sed -n '1,20p' "${body}" | tee -a "${OUTPUT}" >/dev/null || true
    rm -f "${body}"
    fail "${ns} ${name} expected HTTP 200, got ${status}: ${url}"
    return 0
  fi
  if [[ ! -s "${body}" ]]; then
    rm -f "${body}"
    fail "${ns} ${name} returned an empty body"
    return 0
  fi
  local preview
  preview="$(tr -d '\n' <"${body}" | cut -c1-160)"
  rm -f "${body}"
  log "PASS: ${ns} ${name} HTTP 200 body=${preview}"
}

wait_for_port_forward() {
  local ns="$1"
  local port="$2"
  local log_file="$3"
  local pid="$4"
  local i
  for i in $(seq 1 40); do
    if curl -sS --max-time 1 "http://127.0.0.1:${port}/live" >/dev/null 2>&1; then
      return 0
    fi
    if ! kill -0 "${pid}" >/dev/null 2>&1; then
      log "${ns} port-forward log:"
      sed -n '1,40p' "${log_file}" | tee -a "${OUTPUT}" >/dev/null || true
      return 1
    fi
    sleep 0.25
  done
  log "${ns} port-forward log:"
  sed -n '1,40p' "${log_file}" | tee -a "${OUTPUT}" >/dev/null || true
  return 1
}

smoke_namespace() {
  local ns="$1"
  if ! kubectl_cmd get ns "${ns}" >/dev/null 2>&1; then
    fail "namespace missing: ${ns}"
    return 0
  fi
  if ! kubectl_cmd -n "${ns}" get deploy "${SHARED_REST_DEPLOYMENT}" >/dev/null 2>&1; then
    fail "deployment missing: ${ns}/${SHARED_REST_DEPLOYMENT}"
    return 0
  fi

  local port log_file pid
  port="$(pick_free_port)"
  log_file="${ROOT}/tmp/platform-shared-rest-smoke-${ns}.portforward.log"
  : >"${log_file}"
  log "INFO: port-forward ${ns}/${SHARED_REST_DEPLOYMENT} local=127.0.0.1:${port} remote=${SHARED_REST_PORT}"
  kubectl_cmd -n "${ns}" port-forward --address 127.0.0.1 "deploy/${SHARED_REST_DEPLOYMENT}" "${port}:${SHARED_REST_PORT}" >"${log_file}" 2>&1 &
  pid="$!"
  port_forward_pids+=("${pid}")

  if ! wait_for_port_forward "${ns}" "${port}" "${log_file}" "${pid}"; then
    fail "port-forward did not become ready: ${ns}/${SHARED_REST_DEPLOYMENT}"
    return 0
  fi

  curl_expect_200 "${ns}" "/health" "http://127.0.0.1:${port}/health"
  curl_expect_200 "${ns}" "/ready" "http://127.0.0.1:${port}/ready"
  curl_expect_200 "${ns}" "/live" "http://127.0.0.1:${port}/live"
  curl_expect_200 "${ns}" "/metrics" "http://127.0.0.1:${port}/metrics"

  kill "${pid}" >/dev/null 2>&1 || true
  wait "${pid}" >/dev/null 2>&1 || true
}

log "platform shared-rest smoke"
if [[ -n "${KUBE_CONTEXT}" ]]; then
  log "kube_context=${KUBE_CONTEXT}"
else
  log "kube_context=$(kubectl config current-context 2>/dev/null || true)"
fi
log "deployment=${SHARED_REST_DEPLOYMENT}"
log "namespaces=${DATA_NAMESPACES}"

require_tool kubectl >/dev/null || true
require_tool curl >/dev/null || true
require_tool python3 >/dev/null || true

if ((failures == 0)); then
  for ns in ${DATA_NAMESPACES}; do
    smoke_namespace "${ns}"
  done
fi

log "summary: failures=${failures} output=${OUTPUT}"
if ((failures > 0)); then
  exit 1
fi
