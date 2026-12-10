#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON:-}"
TARGET_IMAGE="${TARGET_IMAGE:-${EXPECTED_SHARED_REST_IMAGE:-}}"
ROLLOUT_PLAN_JSON="${ROLLOUT_PLAN_JSON:-${ROOT}/tmp/production-rollout-plan.json}"
OUTPUT="${OUTPUT:-${ROOT}/tmp/production-evidence-collect.txt}"
SUMMARY="${SUMMARY:-${ROOT}/tmp/production-evidence-collect.json}"

KUBE_CONTEXT="${KUBE_CONTEXT:-}"
EXPECTED_CONTEXT="${EXPECTED_CONTEXT:-${KUBE_CONTEXT:-}}"
DATA_NAMESPACES="${DATA_NAMESPACES:-supabase-shard-001 supabase-shard-002 supabase-shard-003}"
EXPECTED_GLOBAL_PROXY_IMAGE="${EXPECTED_GLOBAL_PROXY_IMAGE:-}"
EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM:-}"
PUBLIC_STATUS_URL="${PUBLIC_STATUS_URL:-}"
BASE_URL="${BASE_URL:-}"
URL="${URL:-}"
AUTH_HEADER="${AUTH_HEADER:-}"
AUTH_BEARER="${AUTH_BEARER:-}"
APIKEY="${APIKEY:-}"
REQUESTS="${REQUESTS:-1200}"
CONCURRENCY="${CONCURRENCY:-48}"

RUN_REGISTRY="${RUN_REGISTRY:-true}"
RUN_SECURITY_SCAN="${RUN_SECURITY_SCAN:-true}"
RUN_PLATFORM="${RUN_PLATFORM:-true}"
RUN_PLATFORM_SMOKE="${RUN_PLATFORM_SMOKE:-true}"
RUN_LIVE_REGRESSION="${RUN_LIVE_REGRESSION:-auto}"
RUN_LIVE_LOAD="${RUN_LIVE_LOAD:-auto}"
RUN_PRODUCTION_SIGNOFF="${RUN_PRODUCTION_SIGNOFF:-auto}"
RUN_AUDIT="${RUN_AUDIT:-true}"
STOP_ON_FAIL="${STOP_ON_FAIL:-false}"

mkdir -p "$(dirname "${OUTPUT}")" "$(dirname "${SUMMARY}")"
: >"${OUTPUT}"

log() {
  echo "$*" | tee -a "${OUTPUT}"
}

usage() {
  cat >&2 <<'EOF'
usage:
  TARGET_IMAGE=registry/repository:tag scripts/production-evidence-collect.sh

Optional:
  RELEASE_CANDIDATE_JSON  Release candidate JSON. Defaults to latest tmp/release-candidate-*.json.
  ROLLOUT_PLAN_JSON       Optional production rollout plan JSON. Default: tmp/production-rollout-plan.json.
  KUBE_CONTEXT            Kubernetes context for read-only platform checks.
  EXPECTED_CONTEXT        Expected Kubernetes context. Defaults to KUBE_CONTEXT.
  DATA_NAMESPACES         Shard namespaces.
  EXPECTED_GLOBAL_PROXY_IMAGE  Required for strict platform/signoff checks.
  EXPECTED_IMAGE_PLATFORM      Optional expected RC platform, e.g. linux/arm64.
  BASE_URL                Post-rollout project REST base URL. Required for live regression/signoff.
  URL                     Full read-only URL for live load. Optional alternative to BASE_URL for live-load only.
  AUTH_BEARER/AUTH_HEADER/APIKEY  Auth for live regression/load/signoff.
  REQUESTS/CONCURRENCY    Live load settings.
  RUN_*                   true, false, or auto for live gates.
  OUTPUT                  Text log. Default: tmp/production-evidence-collect.txt.
  SUMMARY                 JSON summary. Default: tmp/production-evidence-collect.json.
  STOP_ON_FAIL            false by default, so all read-only evidence is collected.

This script does not push images and does not modify Kubernetes. It only runs
read-only registry, platform, pod-smoke, live regression/load, production
signoff, and final audit checks, writing fresh evidence files for the target tag.
EOF
}

require_tool() {
  local tool="$1"
  if ! command -v "${tool}" >/dev/null 2>&1; then
    log "FAIL missing required tool: ${tool}"
    return 1
  fi
}

join_by() {
  local sep="$1"
  shift
  local out=""
  local item
  for item in "$@"; do
    if [[ -n "${out}" ]]; then
      out+="${sep}"
    fi
    out+="${item}"
  done
  printf '%s' "${out}"
}

json_array() {
  python3 - "$@" <<'PY'
import json
import sys

print(json.dumps(sys.argv[1:]))
PY
}

missing_reason() {
  if (($# == 0)); then
    printf ''
    return 0
  fi
  printf 'missing %s' "$(join_by ', ' "$@")"
}

latest_release_candidate() {
  find "${ROOT}/tmp" -maxdepth 1 -type f -name 'release-candidate-*.json' ! -name 'release-candidate-current-check-*.json' -printf '%T@ %p\n' 2>/dev/null \
    | sort -rn \
    | awk 'NR==1 {print $2}'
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

json_value() {
  local path="$1"
  local expr="$2"
  python3 - "$path" "$expr" <<'PY'
import json
import sys
from pathlib import Path

path = Path(sys.argv[1])
expr = sys.argv[2].split(".")
if not path.exists():
    raise SystemExit(1)
value = json.loads(path.read_text())
for key in expr:
    if isinstance(value, dict):
        value = value.get(key)
    else:
        value = None
    if value is None:
        raise SystemExit(1)
print(value)
PY
}

if [[ -z "${RELEASE_CANDIDATE_JSON}" ]]; then
  RELEASE_CANDIDATE_JSON="$(latest_release_candidate)"
fi
if [[ -z "${RELEASE_CANDIDATE_JSON}" || ! -f "${RELEASE_CANDIDATE_JSON}" ]]; then
  usage
  log "FAIL release candidate JSON not found: ${RELEASE_CANDIDATE_JSON:-<empty>}"
  exit 2
fi
if [[ -z "${TARGET_IMAGE}" && -f "${ROLLOUT_PLAN_JSON}" ]]; then
  TARGET_IMAGE="$(json_value "${ROLLOUT_PLAN_JSON}" target_image 2>/dev/null || true)"
fi
if [[ -z "${TARGET_IMAGE}" ]]; then
  usage
  log "FAIL TARGET_IMAGE is required"
  exit 2
fi

target_tag="$(
TARGET_IMAGE="${TARGET_IMAGE}" python3 - <<'PY'
import os
image = os.environ["TARGET_IMAGE"]
last = image.rsplit("/", 1)[-1]
if ":" not in last or "@" in image:
    raise SystemExit("TARGET_IMAGE must be an explicit tag reference")
print(last.rsplit(":", 1)[-1])
PY
)"

REGISTRY_IMAGE_JSON="${REGISTRY_IMAGE_JSON:-${ROOT}/tmp/registry-image-check-${target_tag}.json}"
SECURITY_SCAN_JSON="${SECURITY_SCAN_JSON:-${ROOT}/tmp/trivy-shared-rest-${target_tag}.json}"
SECURITY_SCAN_REPORT="${SECURITY_SCAN_REPORT:-${ROOT}/tmp/trivy-shared-rest-${target_tag}.txt}"
CANDIDATE_CHECK_JSON="${CANDIDATE_CHECK_JSON:-${ROOT}/tmp/release-candidate-current-check-${target_tag}.json}"
PLATFORM_READINESS_LOG="${PLATFORM_READINESS_LOG:-${ROOT}/tmp/platform-readiness-${target_tag}.txt}"
PLATFORM_SMOKE_LOG="${PLATFORM_SMOKE_LOG:-${ROOT}/tmp/platform-shared-rest-smoke-${target_tag}.txt}"
LIVE_REGRESSION_LOG="${LIVE_REGRESSION_LOG:-${ROOT}/tmp/live-regression-prod.txt}"
LIVE_LOAD_JSON="${LIVE_LOAD_JSON:-${ROOT}/tmp/live-load-summary.json}"
LIVE_SIGNOFF_LOG="${LIVE_SIGNOFF_LOG:-${ROOT}/tmp/production-signoff-live.txt}"
AUDIT_JSON="${AUDIT_JSON:-${ROOT}/tmp/production-completion-audit.json}"
AUDIT_REPORT="${AUDIT_REPORT:-${ROOT}/tmp/production-completion-audit.md}"

steps_json="${ROOT}/tmp/production-evidence-steps-${target_tag}.jsonl"
: >"${steps_json}"

record_step() {
  local name="$1"
  local status="$2"
  local evidence="$3"
  local detail="$4"
  local missing_inputs="${5:-[]}"
  STEP_NAME="${name}" STEP_STATUS="${status}" STEP_EVIDENCE="${evidence}" STEP_DETAIL="${detail}" STEP_MISSING_INPUTS="${missing_inputs}" python3 - <<'PY' >>"${steps_json}"
import json
import os

print(json.dumps({
    "name": os.environ["STEP_NAME"],
    "status": os.environ["STEP_STATUS"],
    "evidence": os.environ["STEP_EVIDENCE"],
    "detail": os.environ["STEP_DETAIL"],
    "missing_inputs": json.loads(os.environ["STEP_MISSING_INPUTS"]),
}, sort_keys=True))
PY
}

failures=0

run_step() {
  local name="$1"
  local evidence="$2"
  shift 2
  log "STEP ${name}: evidence=${evidence}"
  if "$@" 2>&1 | tee -a "${OUTPUT}"; then
    log "PASS ${name}"
    record_step "${name}" "pass" "${evidence}" "executed"
    return 0
  fi
  failures=$((failures + 1))
  log "FAIL ${name}"
  record_step "${name}" "fail" "${evidence}" "executed"
  if [[ "${STOP_ON_FAIL}" == "true" ]]; then
    return 1
  fi
  return 0
}

skip_step() {
  local name="$1"
  local evidence="$2"
  local reason="$3"
  local missing_inputs="${4:-[]}"
  log "SKIP ${name}: ${reason}"
  mkdir -p "$(dirname "${evidence}")"
  {
    echo "SKIP ${name}"
    echo "target_image=${TARGET_IMAGE}"
    echo "reason=${reason}"
  } >"${evidence}"
  record_step "${name}" "skip" "${evidence}" "${reason}" "${missing_inputs}"
}

write_skipped_load_json() {
  local reason="$1"
  mkdir -p "$(dirname "${LIVE_LOAD_JSON}")"
  REASON="${reason}" TARGET_IMAGE="${TARGET_IMAGE}" python3 - <<'PY' >"${LIVE_LOAD_JSON}"
import json
import os

print(json.dumps({
    "skipped": True,
    "reason": os.environ["REASON"],
    "target_image": os.environ["TARGET_IMAGE"],
    "requests": 0,
    "completed": 0,
    "failure_lines": 1,
    "p95_seconds": 0,
    "p99_seconds": 0,
    "p95_max_seconds": 0,
    "p99_max_seconds": 0,
}, sort_keys=True))
PY
}

check_release_candidate_current() {
  local current_digest="$1"
  mkdir -p "$(dirname "${CANDIDATE_CHECK_JSON}")"
  RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" \
  TARGET_IMAGE="${TARGET_IMAGE}" \
  TARGET_TAG="${target_tag}" \
  CURRENT_SOURCE_DIGEST="${current_digest}" \
  EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM}" \
  OUTPUT="${CANDIDATE_CHECK_JSON}" \
  python3 - <<'PY'
import json
import os
from pathlib import Path

rc_path = Path(os.environ["RELEASE_CANDIDATE_JSON"])
target = os.environ["TARGET_IMAGE"]
target_tag = os.environ["TARGET_TAG"]
current_digest = os.environ["CURRENT_SOURCE_DIGEST"]
expected_platform = os.environ["EXPECTED_IMAGE_PLATFORM"]
out_path = Path(os.environ["OUTPUT"])

errors = []
try:
    rc = json.loads(rc_path.read_text())
except Exception as exc:
    rc = {}
    errors.append(f"failed to read release candidate JSON: {exc}")

source_digest = rc.get("source_digest", "")
rc_tag = rc.get("tag", "")
image = rc.get("image", "")
image_id = rc.get("image_id", "")
platform = rc.get("platform") or f"{rc.get('os', '')}/{rc.get('architecture', '')}"
if source_digest != current_digest:
    errors.append(f"source digest mismatch: rc={source_digest or '<missing>'} current={current_digest}")
if rc_tag != target_tag:
    errors.append(f"tag mismatch: rc={rc_tag or '<missing>'} target={target_tag}")
if not image:
    errors.append("release candidate image is missing")
if not image_id:
    errors.append("release candidate image_id is missing")
if rc.get("container_smoke") != "passed":
    errors.append(f"container smoke is not passed: {rc.get('container_smoke')!r}")
if rc.get("user") != "nonroot:nonroot":
    errors.append(f"image user is not nonroot:nonroot: {rc.get('user')!r}")
if "3000/tcp" not in (rc.get("exposed_ports") or []):
    errors.append("image does not expose 3000/tcp in release candidate metadata")
if expected_platform and platform != expected_platform:
    errors.append(f"platform mismatch: rc={platform or '<missing>'} expected={expected_platform}")

summary = {
    "ok": not errors,
    "errors": errors,
    "release_candidate_json": str(rc_path),
    "release_candidate_image": image,
    "release_candidate_image_id": image_id,
    "release_candidate_platform": platform,
    "expected_image_platform": expected_platform,
    "release_candidate_tag": rc_tag,
    "target_image": target,
    "target_tag": target_tag,
    "source_digest": source_digest,
    "current_source_digest": current_digest,
}
out_path.write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
if errors:
    raise SystemExit("; ".join(errors))
print(
    "release candidate current check passed: "
    f"tag={rc_tag} source_digest={source_digest} image={image}"
)
PY
}

has_live_regression_target=false
if [[ -n "${BASE_URL}" ]]; then
  has_live_regression_target=true
fi
has_live_load_target=false
if [[ -n "${BASE_URL}" || -n "${URL}" ]]; then
  has_live_load_target=true
fi
has_live_auth=false
if [[ -n "${AUTH_HEADER}" || -n "${AUTH_BEARER}" || -n "${APIKEY}" ]]; then
  has_live_auth=true
fi
has_platform_context=false
if [[ -n "${KUBE_CONTEXT}" || -n "${EXPECTED_CONTEXT}" ]]; then
  has_platform_context=true
fi

platform_missing=()
if [[ "${has_platform_context}" != "true" ]]; then
  platform_missing+=("KUBE_CONTEXT or EXPECTED_CONTEXT")
fi

live_regression_missing=()
if [[ "${has_live_regression_target}" != "true" ]]; then
  live_regression_missing+=("BASE_URL")
fi
if [[ "${has_live_auth}" != "true" ]]; then
  live_regression_missing+=("AUTH_HEADER or AUTH_BEARER or APIKEY")
fi

live_load_missing=()
if [[ "${has_live_load_target}" != "true" ]]; then
  live_load_missing+=("BASE_URL or URL")
fi
if [[ "${has_live_auth}" != "true" ]]; then
  live_load_missing+=("AUTH_HEADER or AUTH_BEARER or APIKEY")
fi

signoff_missing=("${live_regression_missing[@]}")
if [[ "${has_platform_context}" != "true" ]]; then
  signoff_missing+=("KUBE_CONTEXT or EXPECTED_CONTEXT")
fi
if [[ -z "${EXPECTED_GLOBAL_PROXY_IMAGE}" ]]; then
  signoff_missing+=("EXPECTED_GLOBAL_PROXY_IMAGE")
fi

log "production evidence collection"
log "target_image=${TARGET_IMAGE}"
log "target_tag=${target_tag}"
log "release_candidate_json=${RELEASE_CANDIDATE_JSON}"
log "output=${OUTPUT}"
log "summary=${SUMMARY}"
current_source_digest="$(source_digest)"
log "current_source_digest=${current_source_digest}"
if [[ -n "${EXPECTED_IMAGE_PLATFORM}" ]]; then
  log "expected_image_platform=${EXPECTED_IMAGE_PLATFORM}"
fi
log "run_registry=${RUN_REGISTRY}"
log "run_security_scan=${RUN_SECURITY_SCAN}"
log "run_platform=${RUN_PLATFORM}"
log "run_platform_smoke=${RUN_PLATFORM_SMOKE}"
log "run_live_regression=${RUN_LIVE_REGRESSION}"
log "run_live_load=${RUN_LIVE_LOAD}"
log "run_production_signoff=${RUN_PRODUCTION_SIGNOFF}"
if [[ -n "${URL}" ]]; then
  log "live_load_url=${URL}"
fi

require_tool python3 >/dev/null || true
require_tool sha256sum >/dev/null || true

run_step release-candidate-current "${CANDIDATE_CHECK_JSON}" \
  check_release_candidate_current "${current_source_digest}"

if [[ "${RUN_REGISTRY}" == "true" ]]; then
  run_step registry-image-check "${REGISTRY_IMAGE_JSON}" \
    env IMAGE="${TARGET_IMAGE}" RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" OUTPUT="${REGISTRY_IMAGE_JSON}" "${ROOT}/scripts/registry-image-check.sh"
fi

if [[ "${RUN_SECURITY_SCAN}" == "true" ]]; then
  run_step security-scan "${SECURITY_SCAN_JSON}" \
    env IMAGE="${TARGET_IMAGE}" RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" OUTPUT="${SECURITY_SCAN_JSON}" REPORT="${SECURITY_SCAN_REPORT}" "${ROOT}/scripts/security-scan.sh"
fi

if [[ "${RUN_PLATFORM}" == "true" ]]; then
  if ((${#platform_missing[@]} > 0)); then
    skip_step platform-readiness "${PLATFORM_READINESS_LOG}" "$(missing_reason "${platform_missing[@]}")" "$(json_array "${platform_missing[@]}")"
  else
    run_step platform-readiness "${PLATFORM_READINESS_LOG}" \
      env KUBE_CONTEXT="${KUBE_CONTEXT}" EXPECTED_CONTEXT="${EXPECTED_CONTEXT}" DATA_NAMESPACES="${DATA_NAMESPACES}" EXPECTED_SHARED_REST_IMAGE="${TARGET_IMAGE}" EXPECTED_GLOBAL_PROXY_IMAGE="${EXPECTED_GLOBAL_PROXY_IMAGE}" PUBLIC_STATUS_URL="${PUBLIC_STATUS_URL}" STRICT=true OUTPUT="${PLATFORM_READINESS_LOG}" "${ROOT}/scripts/platform-readiness-check.sh"
  fi
fi

if [[ "${RUN_PLATFORM_SMOKE}" == "true" ]]; then
  if ((${#platform_missing[@]} > 0)); then
    skip_step platform-shared-rest-smoke "${PLATFORM_SMOKE_LOG}" "$(missing_reason "${platform_missing[@]}")" "$(json_array "${platform_missing[@]}")"
  else
    run_step platform-shared-rest-smoke "${PLATFORM_SMOKE_LOG}" \
      env KUBE_CONTEXT="${KUBE_CONTEXT}" DATA_NAMESPACES="${DATA_NAMESPACES}" OUTPUT="${PLATFORM_SMOKE_LOG}" make -C "${ROOT}" platform-shared-rest-smoke
  fi
fi

if [[ "${RUN_LIVE_REGRESSION}" == "true" || "${RUN_LIVE_REGRESSION}" == "auto" ]]; then
  if [[ "${RUN_LIVE_REGRESSION}" == "auto" && ${#live_regression_missing[@]} -gt 0 ]]; then
    skip_step live-regression "${LIVE_REGRESSION_LOG}" "$(missing_reason "${live_regression_missing[@]}")" "$(json_array "${live_regression_missing[@]}")"
  else
    run_step live-regression "${LIVE_REGRESSION_LOG}" \
      env BASE_URL="${BASE_URL}" AUTH_HEADER="${AUTH_HEADER}" AUTH_BEARER="${AUTH_BEARER}" APIKEY="${APIKEY}" OUTPUT="${LIVE_REGRESSION_LOG}" make -C "${ROOT}" live-regression
  fi
fi

if [[ "${RUN_LIVE_LOAD}" == "true" || "${RUN_LIVE_LOAD}" == "auto" ]]; then
  if [[ "${RUN_LIVE_LOAD}" == "auto" && ${#live_load_missing[@]} -gt 0 ]]; then
    live_load_reason="$(missing_reason "${live_load_missing[@]}")"
    write_skipped_load_json "${live_load_reason}"
    record_step "live-load" "skip" "${LIVE_LOAD_JSON}" "${live_load_reason}" "$(json_array "${live_load_missing[@]}")"
    log "SKIP live-load: ${live_load_reason}"
  else
    run_step live-load "${LIVE_LOAD_JSON}" \
      env BASE_URL="${BASE_URL}" URL="${URL}" AUTH_HEADER="${AUTH_HEADER}" AUTH_BEARER="${AUTH_BEARER}" APIKEY="${APIKEY}" REQUESTS="${REQUESTS}" CONCURRENCY="${CONCURRENCY}" LOAD_SUMMARY="${LIVE_LOAD_JSON}" make -C "${ROOT}" live-load
  fi
fi

if [[ "${RUN_PRODUCTION_SIGNOFF}" == "true" || "${RUN_PRODUCTION_SIGNOFF}" == "auto" ]]; then
  if [[ "${RUN_PRODUCTION_SIGNOFF}" == "auto" && ${#signoff_missing[@]} -gt 0 ]]; then
    skip_step production-signoff "${LIVE_SIGNOFF_LOG}" "$(missing_reason "${signoff_missing[@]}")" "$(json_array "${signoff_missing[@]}")"
  else
    run_step production-signoff "${LIVE_SIGNOFF_LOG}" \
      env BASE_URL="${BASE_URL}" URL="${URL}" AUTH_HEADER="${AUTH_HEADER}" AUTH_BEARER="${AUTH_BEARER}" APIKEY="${APIKEY}" KUBE_CONTEXT="${KUBE_CONTEXT}" EXPECTED_CONTEXT="${EXPECTED_CONTEXT}" DATA_NAMESPACES="${DATA_NAMESPACES}" EXPECTED_SHARED_REST_IMAGE="${TARGET_IMAGE}" EXPECTED_GLOBAL_PROXY_IMAGE="${EXPECTED_GLOBAL_PROXY_IMAGE}" PUBLIC_STATUS_URL="${PUBLIC_STATUS_URL}" OUTPUT="${LIVE_SIGNOFF_LOG}" make -C "${ROOT}" production-signoff
  fi
fi

if [[ "${RUN_AUDIT}" == "true" ]]; then
  run_step production-audit "${AUDIT_JSON}" \
    env RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" REGISTRY_IMAGE_JSON="${REGISTRY_IMAGE_JSON}" SECURITY_SCAN_JSON="${SECURITY_SCAN_JSON}" PLATFORM_READINESS_LOG="${PLATFORM_READINESS_LOG}" PLATFORM_SMOKE_LOG="${PLATFORM_SMOKE_LOG}" LIVE_REGRESSION_LOG="${LIVE_REGRESSION_LOG}" LIVE_LOAD_JSON="${LIVE_LOAD_JSON}" LIVE_SIGNOFF_LOG="${LIVE_SIGNOFF_LOG}" EXPECTED_PUBLISHED_IMAGE="${TARGET_IMAGE}" EXPECTED_PUBLISHED_TAG="${target_tag}" EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM}" OUTPUT="${AUDIT_JSON}" REPORT="${AUDIT_REPORT}" "${ROOT}/scripts/production-completion-audit.sh"
fi

TARGET_IMAGE="${TARGET_IMAGE}" \
TARGET_TAG="${target_tag}" \
RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" \
CURRENT_SOURCE_DIGEST="${current_source_digest}" \
EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM}" \
STEPS_JSON="${steps_json}" \
SUMMARY="${SUMMARY}" \
FAILURES="${failures}" \
OUTPUT="${OUTPUT}" \
REGISTRY_IMAGE_JSON="${REGISTRY_IMAGE_JSON}" \
SECURITY_SCAN_JSON="${SECURITY_SCAN_JSON}" \
SECURITY_SCAN_REPORT="${SECURITY_SCAN_REPORT}" \
CANDIDATE_CHECK_JSON="${CANDIDATE_CHECK_JSON}" \
PLATFORM_READINESS_LOG="${PLATFORM_READINESS_LOG}" \
PLATFORM_SMOKE_LOG="${PLATFORM_SMOKE_LOG}" \
LIVE_REGRESSION_LOG="${LIVE_REGRESSION_LOG}" \
LIVE_LOAD_JSON="${LIVE_LOAD_JSON}" \
LIVE_SIGNOFF_LOG="${LIVE_SIGNOFF_LOG}" \
AUDIT_JSON="${AUDIT_JSON}" \
AUDIT_REPORT="${AUDIT_REPORT}" \
MISSING_PLATFORM_INPUTS="$(json_array "${platform_missing[@]}")" \
MISSING_LIVE_REGRESSION_INPUTS="$(json_array "${live_regression_missing[@]}")" \
MISSING_LIVE_LOAD_INPUTS="$(json_array "${live_load_missing[@]}")" \
MISSING_SIGNOFF_INPUTS="$(json_array "${signoff_missing[@]}")" \
python3 - <<'PY'
import json
import os
from pathlib import Path

steps_path = Path(os.environ["STEPS_JSON"])
steps = [json.loads(line) for line in steps_path.read_text().splitlines() if line.strip()]
passed = sum(1 for step in steps if step.get("status") == "pass")
failed = sum(1 for step in steps if step.get("status") == "fail")
skipped = sum(1 for step in steps if step.get("status") == "skip")
rc_path = Path(os.environ["RELEASE_CANDIDATE_JSON"])
try:
    rc = json.loads(rc_path.read_text())
except Exception:
    rc = {}
if failed:
    status = "fail"
elif skipped:
    status = "incomplete"
else:
    status = "pass"
summary = {
    "status": status,
    "target_image": os.environ["TARGET_IMAGE"],
    "target_tag": os.environ["TARGET_TAG"],
    "expected_image_platform": os.environ["EXPECTED_IMAGE_PLATFORM"],
    "release_candidate_json": os.environ["RELEASE_CANDIDATE_JSON"],
    "release_candidate": {
        "container_smoke": rc.get("container_smoke"),
        "current_source_digest": os.environ["CURRENT_SOURCE_DIGEST"],
        "expected_image_platform": os.environ["EXPECTED_IMAGE_PLATFORM"],
        "image": rc.get("image"),
        "image_id": rc.get("image_id"),
        "matches_current_source": bool(rc.get("source_digest") == os.environ["CURRENT_SOURCE_DIGEST"]),
        "platform": rc.get("platform") or f"{rc.get('os', '')}/{rc.get('architecture', '')}",
        "source_digest": rc.get("source_digest"),
        "tag": rc.get("tag"),
        "target_image": os.environ["TARGET_IMAGE"],
    },
    "current_source_digest": os.environ["CURRENT_SOURCE_DIGEST"],
    "output": os.environ["OUTPUT"],
    "evidence_paths": {
        "audit_json": os.environ["AUDIT_JSON"],
        "audit_report": os.environ["AUDIT_REPORT"],
        "candidate_check_json": os.environ["CANDIDATE_CHECK_JSON"],
        "live_load_json": os.environ["LIVE_LOAD_JSON"],
        "live_regression_log": os.environ["LIVE_REGRESSION_LOG"],
        "live_signoff_log": os.environ["LIVE_SIGNOFF_LOG"],
        "platform_readiness_log": os.environ["PLATFORM_READINESS_LOG"],
        "platform_smoke_log": os.environ["PLATFORM_SMOKE_LOG"],
        "registry_image_json": os.environ["REGISTRY_IMAGE_JSON"],
        "security_scan_json": os.environ["SECURITY_SCAN_JSON"],
        "security_scan_report": os.environ["SECURITY_SCAN_REPORT"],
    },
    "failures": int(os.environ["FAILURES"]),
    "passed": passed,
    "failed": failed,
    "skipped": skipped,
    "missing_inputs": {
        "platform": json.loads(os.environ["MISSING_PLATFORM_INPUTS"]),
        "live": json.loads(os.environ["MISSING_LIVE_REGRESSION_INPUTS"]),
        "live_regression": json.loads(os.environ["MISSING_LIVE_REGRESSION_INPUTS"]),
        "live_load": json.loads(os.environ["MISSING_LIVE_LOAD_INPUTS"]),
        "production_signoff": json.loads(os.environ["MISSING_SIGNOFF_INPUTS"]),
    },
    "steps": steps,
}
Path(os.environ["SUMMARY"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
PY

log "summary: failures=${failures} output=${OUTPUT} json=${SUMMARY}"
if ((failures > 0)); then
  exit 1
fi
