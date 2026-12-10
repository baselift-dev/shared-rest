#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MODE="${MODE:-live}"
OUTPUT="${OUTPUT:-${ROOT}/tmp/production-signoff-${MODE}.txt}"
RUN_VERIFY="${RUN_VERIFY:-true}"
RUN_CONFORMANCE="${RUN_CONFORMANCE:-true}"
RUN_PRESSURE="${RUN_PRESSURE:-true}"
RUN_LOCAL_LIVE_REGRESSION="${RUN_LOCAL_LIVE_REGRESSION:-true}"
RUN_LOCAL_LIVE_LOAD="${RUN_LOCAL_LIVE_LOAD:-true}"
RUN_REGISTRY_IMAGE_CHECK="${RUN_REGISTRY_IMAGE_CHECK:-true}"
RUN_PLATFORM="${RUN_PLATFORM:-true}"
RUN_PLATFORM_SMOKE="${RUN_PLATFORM_SMOKE:-true}"
RUN_LIVE_REGRESSION="${RUN_LIVE_REGRESSION:-true}"
RUN_LIVE_LOAD="${RUN_LIVE_LOAD:-true}"
RUN_FULL_WAI="${RUN_FULL_WAI:-}"
STOP_ON_FAIL="${STOP_ON_FAIL:-true}"

case "${MODE}" in
  local|live) ;;
  *)
    echo "unsupported MODE=${MODE}; expected local or live" >&2
    exit 2
    ;;
esac

if [[ -z "${RUN_FULL_WAI}" ]]; then
  if [[ "${MODE}" == "live" ]]; then
    RUN_FULL_WAI=true
  else
    RUN_FULL_WAI=false
  fi
fi

mkdir -p "${ROOT}/tmp"
: >"${OUTPUT}"

log() {
  echo "$*" | tee -a "${OUTPUT}"
}

failures=0

run_step() {
  local name="$1"
  shift
  log "STEP ${name}: $*"
  if "$@" 2>&1 | tee -a "${OUTPUT}"; then
    log "PASS ${name}"
    return 0
  fi
  failures=$((failures + 1))
  log "FAIL ${name}"
  if [[ "${STOP_ON_FAIL}" == "true" ]]; then
    log "summary: mode=${MODE} failures=${failures} source_digest=${SIGNOFF_SOURCE_DIGEST} output=${OUTPUT}"
    exit 1
  fi
  return 1
}

require_live_env() {
  local missing=()
  if [[ "${RUN_LIVE_REGRESSION}" == "true" && -z "${BASE_URL:-}" ]]; then
    missing+=("BASE_URL")
  elif [[ "${RUN_LIVE_REGRESSION}" != "true" && "${RUN_LIVE_LOAD}" == "true" && -z "${BASE_URL:-}" && -z "${URL:-}" ]]; then
    missing+=("BASE_URL or URL")
  fi
  if [[ "${RUN_LIVE_REGRESSION}" == "true" || "${RUN_LIVE_LOAD}" == "true" ]]; then
    [[ -n "${AUTH_HEADER:-}" || -n "${AUTH_BEARER:-}" || -n "${APIKEY:-}" ]] || missing+=("AUTH_HEADER or AUTH_BEARER or APIKEY")
  fi
  [[ -n "${EXPECTED_CONTEXT:-}" ]] || missing+=("EXPECTED_CONTEXT")
  [[ -n "${EXPECTED_SHARED_REST_IMAGE:-}" ]] || missing+=("EXPECTED_SHARED_REST_IMAGE")
  [[ -n "${EXPECTED_GLOBAL_PROXY_IMAGE:-}" ]] || missing+=("EXPECTED_GLOBAL_PROXY_IMAGE")
  if ((${#missing[@]} > 0)); then
    log "missing live signoff configuration:"
    local item
    for item in "${missing[@]}"; do
      log "- ${item}"
    done
    exit 2
  fi
}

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

SIGNOFF_SOURCE_DIGEST="$(source_digest)"

log "production signoff"
log "mode=${MODE}"
log "output=${OUTPUT}"
log "source_digest=${SIGNOFF_SOURCE_DIGEST}"
log "run_verify=${RUN_VERIFY}"
log "run_conformance=${RUN_CONFORMANCE}"
log "run_pressure=${RUN_PRESSURE}"
log "run_registry_image_check=${RUN_REGISTRY_IMAGE_CHECK}"
log "run_platform_smoke=${RUN_PLATFORM_SMOKE}"
log "run_full_wai=${RUN_FULL_WAI}"

if [[ "${MODE}" == "live" ]]; then
  require_live_env
  log "live_base=${BASE_URL:-${URL:-}}"
  log "expected_context=${EXPECTED_CONTEXT}"
  if [[ -n "${KUBE_CONTEXT:-}" ]]; then
    log "kube_context=${KUBE_CONTEXT}"
  fi
  log "expected_shared_rest_image=${EXPECTED_SHARED_REST_IMAGE}"
  log "expected_global_proxy_image=${EXPECTED_GLOBAL_PROXY_IMAGE}"
fi

if [[ "${RUN_VERIFY}" == "true" ]]; then
  run_step verify make verify
fi

if [[ "${RUN_CONFORMANCE}" == "true" ]]; then
  run_step conformance make conformance
fi

if [[ "${RUN_FULL_WAI}" == "true" ]]; then
  run_step upstream-wai-full make upstream-wai-conformance-full-local
fi

if [[ "${RUN_PRESSURE}" == "true" ]]; then
  run_step pressure env LOAD_SUMMARY="${ROOT}/tmp/local-pressure-summary.json" make pressure
fi

if [[ "${MODE}" == "local" ]]; then
  if [[ "${RUN_LOCAL_LIVE_REGRESSION}" == "true" ]]; then
    run_step local-live-regression make local-live-regression
  fi
  if [[ "${RUN_LOCAL_LIVE_LOAD}" == "true" ]]; then
    run_step local-live-load make local-live-load
  fi
else
  if [[ "${RUN_REGISTRY_IMAGE_CHECK}" == "true" ]]; then
    run_step registry-image-check env IMAGE="${EXPECTED_SHARED_REST_IMAGE}" make registry-image-check
  fi
  if [[ "${RUN_PLATFORM}" == "true" ]]; then
    run_step platform-readiness-strict make platform-readiness-strict
  fi
  if [[ "${RUN_PLATFORM_SMOKE}" == "true" ]]; then
    run_step platform-shared-rest-smoke make platform-shared-rest-smoke
  fi
  if [[ "${RUN_LIVE_REGRESSION}" == "true" ]]; then
    run_step live-regression make live-regression
  fi
  if [[ "${RUN_LIVE_LOAD}" == "true" ]]; then
    run_step live-load make live-load
  fi
fi

log "summary: mode=${MODE} failures=${failures} source_digest=${SIGNOFF_SOURCE_DIGEST} output=${OUTPUT}"
if ((failures > 0)); then
  exit 1
fi
