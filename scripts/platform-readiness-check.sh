#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUTPUT="${OUTPUT:-${ROOT}/tmp/platform-readiness-summary.txt}"
STRICT="${STRICT:-false}"
KUBE_CONTEXT="${KUBE_CONTEXT:-}"
EXPECTED_CONTEXT="${EXPECTED_CONTEXT:-}"
DATA_NAMESPACES="${DATA_NAMESPACES:-supabase supabase-shard-002}"
CONTROL_NAMESPACE="${CONTROL_NAMESPACE:-supabase-control-plane}"
SHARED_REST_DEPLOYMENT="${SHARED_REST_DEPLOYMENT:-shared-rest}"
GLOBAL_PROXY_DEPLOYMENT="${GLOBAL_PROXY_DEPLOYMENT:-global-proxy}"
EXPECTED_SHARED_REST_IMAGE="${EXPECTED_SHARED_REST_IMAGE:-}"
EXPECTED_GLOBAL_PROXY_IMAGE="${EXPECTED_GLOBAL_PROXY_IMAGE:-}"
MIN_SHARED_REST_NODE_SPREAD="${MIN_SHARED_REST_NODE_SPREAD:-1}"
MIN_GLOBAL_PROXY_NODE_SPREAD="${MIN_GLOBAL_PROXY_NODE_SPREAD:-1}"
PUBLIC_HEALTH_URL="${PUBLIC_HEALTH_URL-}"
PUBLIC_STATUS_URL="${PUBLIC_STATUS_URL:-}"
CURL_TIMEOUT="${CURL_TIMEOUT:-10}"

mkdir -p "${ROOT}/tmp"
: >"${OUTPUT}"

log() {
  echo "$*" | tee -a "${OUTPUT}"
}

warnings=0
failures=0

warn_or_fail() {
  local message="$1"
  if [[ "${STRICT}" == "true" ]]; then
    failures=$((failures + 1))
    log "FAIL: ${message}"
  else
    warnings=$((warnings + 1))
    log "WARN: ${message}"
  fi
}

kubectl_cmd() {
  if [[ -n "${KUBE_CONTEXT}" ]]; then
    kubectl --context "${KUBE_CONTEXT}" "$@"
  else
    kubectl "$@"
  fi
}

require_tool() {
  local tool="$1"
  if ! command -v "${tool}" >/dev/null 2>&1; then
    warn_or_fail "missing required tool: ${tool}"
    return 1
  fi
}

parse_deployment() {
  python3 -c '
import json, sys
d = json.load(sys.stdin)
status = d.get("status") or {}
spec = d.get("spec") or {}
tpl = ((spec.get("template") or {}).get("spec") or {})
selector = (spec.get("selector") or {}).get("matchLabels") or {}
images = ",".join(c.get("image", "") for c in tpl.get("containers", []))
selector_s = ",".join(f"{k}={v}" for k, v in sorted(selector.items()))
print("\t".join([
    str(status.get("readyReplicas") or 0),
    str(spec.get("replicas") or 0),
    images,
    selector_s,
]))
'
}

parse_pods() {
  python3 -c '
import json, sys
pods = json.load(sys.stdin).get("items", [])
ready = []
nodes = set()
for pod in pods:
    status = pod.get("status") or {}
    spec = pod.get("spec") or {}
    statuses = status.get("containerStatuses") or []
    is_ready = status.get("phase") == "Running" and statuses and all(c.get("ready") for c in statuses)
    if is_ready:
        ready.append(pod)
        if spec.get("nodeName"):
            nodes.add(spec["nodeName"])
print("\t".join([
    str(len(pods)),
    str(len(ready)),
    str(len(nodes)),
    ",".join(sorted(nodes)),
]))
'
}

check_http() {
  local name="$1"
  local url="$2"
  if [[ -z "${url}" ]]; then
    log "SKIP: ${name} url not configured"
    return 0
  fi
  local body status
  body="$(mktemp)"
  if ! status="$(curl -sS --max-time "${CURL_TIMEOUT}" -o "${body}" -w '%{http_code}' "${url}")"; then
    rm -f "${body}"
    warn_or_fail "${name} curl failed: ${url}"
    return 0
  fi
  if [[ "${status}" != "200" ]]; then
    log "${name} body:"
    sed -n '1,20p' "${body}" | tee -a "${OUTPUT}" >/dev/null || true
    rm -f "${body}"
    warn_or_fail "${name} expected HTTP 200, got ${status}: ${url}"
    return 0
  fi
  local preview
  preview="$(tr -d '\n' <"${body}" | cut -c1-240)"
  rm -f "${body}"
  log "PASS: ${name} HTTP 200 ${url} body=${preview}"
}

check_deployment() {
  local ns="$1"
  local dep="$2"
  local expected_image="$3"
  local min_node_spread="$4"

  if ! kubectl_cmd get ns "${ns}" >/dev/null 2>&1; then
    warn_or_fail "namespace missing: ${ns}"
    return 0
  fi
  if ! kubectl_cmd -n "${ns}" get deploy "${dep}" >/dev/null 2>&1; then
    warn_or_fail "deployment missing: ${ns}/${dep}"
    return 0
  fi

  local deploy_json ready replicas images selector
  deploy_json="$(kubectl_cmd -n "${ns}" get deploy "${dep}" -o json)"
  IFS=$'\t' read -r ready replicas images selector < <(printf '%s' "${deploy_json}" | parse_deployment)
  log "INFO: deployment ${ns}/${dep} ready=${ready}/${replicas} images=${images} selector=${selector}"

  if [[ "${replicas}" == "0" || "${ready}" != "${replicas}" ]]; then
    warn_or_fail "deployment not fully ready: ${ns}/${dep} ready=${ready}/${replicas}"
  fi
  if [[ -n "${expected_image}" && ",${images}," != *",${expected_image},"* ]]; then
    warn_or_fail "image mismatch for ${ns}/${dep}: expected ${expected_image}, got ${images}"
  fi
  if [[ -z "${selector}" ]]; then
    warn_or_fail "deployment selector is empty: ${ns}/${dep}"
    return 0
  fi

  local pods_json total_pods ready_pods node_count nodes
  pods_json="$(kubectl_cmd -n "${ns}" get pods -l "${selector}" -o json)"
  IFS=$'\t' read -r total_pods ready_pods node_count nodes < <(printf '%s' "${pods_json}" | parse_pods)
  log "INFO: pods ${ns}/${dep} total=${total_pods} ready=${ready_pods} node_spread=${node_count} nodes=${nodes}"
  if (( node_count < min_node_spread )); then
    warn_or_fail "node spread below threshold for ${ns}/${dep}: ${node_count} < ${min_node_spread}"
  fi
}

log "platform readiness check"
log "strict=${STRICT}"
if [[ -n "${KUBE_CONTEXT}" ]]; then
  log "kube_context=${KUBE_CONTEXT}"
fi

if ! require_tool kubectl; then
  log "summary: warnings=${warnings} failures=${failures} output=${OUTPUT}"
  exit 1
fi
require_tool curl >/dev/null || true
require_tool python3 >/dev/null || true

context="${KUBE_CONTEXT}"
if [[ -z "${context}" ]]; then
  context="$(kubectl config current-context 2>/dev/null || true)"
fi
log "context=${context}"
if [[ -n "${EXPECTED_CONTEXT}" && "${context}" != "${EXPECTED_CONTEXT}" ]]; then
  warn_or_fail "context mismatch: expected ${EXPECTED_CONTEXT}, got ${context}"
fi

for ns in ${DATA_NAMESPACES}; do
  check_deployment "${ns}" "${SHARED_REST_DEPLOYMENT}" "${EXPECTED_SHARED_REST_IMAGE}" "${MIN_SHARED_REST_NODE_SPREAD}"
done
if [[ -n "${CONTROL_NAMESPACE}" ]]; then
  check_deployment "${CONTROL_NAMESPACE}" "${GLOBAL_PROXY_DEPLOYMENT}" "${EXPECTED_GLOBAL_PROXY_IMAGE}" "${MIN_GLOBAL_PROXY_NODE_SPREAD}"
fi

check_http "public shared-rest health" "${PUBLIC_HEALTH_URL}"
check_http "public platform status" "${PUBLIC_STATUS_URL}"

log "summary: warnings=${warnings} failures=${failures} output=${OUTPUT}"
if (( failures > 0 )); then
  exit 1
fi
