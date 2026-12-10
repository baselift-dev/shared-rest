#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON:-}"
PUBLISH_PLAN_JSON="${PUBLISH_PLAN_JSON:-${ROOT}/tmp/publish-candidate-plan.json}"
TARGET_IMAGE="${TARGET_IMAGE:-${EXPECTED_SHARED_REST_IMAGE:-}}"
OUTPUT="${OUTPUT:-${ROOT}/tmp/production-rollout-plan.json}"
REPORT="${REPORT:-${ROOT}/tmp/production-rollout-plan.md}"

KUBE_CONTEXT="${KUBE_CONTEXT:-}"
EXPECTED_CONTEXT="${EXPECTED_CONTEXT:-${KUBE_CONTEXT:-}}"
DATA_NAMESPACES="${DATA_NAMESPACES:-supabase-shard-001 supabase-shard-002 supabase-shard-003}"
SHARED_REST_DEPLOYMENT="${SHARED_REST_DEPLOYMENT:-shared-rest}"
SHARED_REST_CONTAINER="${SHARED_REST_CONTAINER:-shared-rest}"
EXPECTED_GLOBAL_PROXY_IMAGE="${EXPECTED_GLOBAL_PROXY_IMAGE:-}"
EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM:-}"
PUBLIC_STATUS_URL="${PUBLIC_STATUS_URL:-}"
BASE_URL="${BASE_URL:-}"
URL="${URL:-}"
AUTH_BEARER="${AUTH_BEARER:-}"
AUTH_HEADER="${AUTH_HEADER:-}"
APIKEY="${APIKEY:-}"
REQUESTS="${REQUESTS:-1200}"
CONCURRENCY="${CONCURRENCY:-48}"

mkdir -p "$(dirname "${OUTPUT}")" "$(dirname "${REPORT}")"

usage() {
  cat >&2 <<'EOF'
usage:
  TARGET_IMAGE=registry/repository:tag scripts/production-rollout-plan.sh

Optional:
  RELEASE_CANDIDATE_JSON    Release candidate JSON. Defaults to latest tmp/release-candidate-*.json.
  PUBLISH_PLAN_JSON         Publish plan JSON. Default: tmp/publish-candidate-plan.json.
  KUBE_CONTEXT              Kubernetes context to include in rollout commands.
  EXPECTED_CONTEXT          Context expected by platform-readiness. Defaults to KUBE_CONTEXT.
  DATA_NAMESPACES           Shard namespaces. Default: supabase-shard-001 supabase-shard-002 supabase-shard-003.
  SHARED_REST_DEPLOYMENT    Deployment name. Default: shared-rest.
  SHARED_REST_CONTAINER     Container name for kubectl set image. Default: shared-rest.
  EXPECTED_GLOBAL_PROXY_IMAGE  Required by live production signoff.
  EXPECTED_IMAGE_PLATFORM      Optional expected RC platform, e.g. linux/arm64.
  PUBLIC_STATUS_URL         Platform status URL.
  BASE_URL                  Post-rollout project REST base URL for live regression/signoff/load.
  URL                       Full read-only URL for live load. Optional alternative to BASE_URL for live-load only.
  AUTH_BEARER/AUTH_HEADER/APIKEY  Auth inputs for live regression/load. Values are redacted in reports.
  REQUESTS/CONCURRENCY      Live-load defaults for the plan.
  OUTPUT                    JSON plan path. Default: tmp/production-rollout-plan.json.
  REPORT                    Markdown plan path. Default: tmp/production-rollout-plan.md.

This script is read-only. It verifies the local release candidate metadata and
generates the exact publish, rollout, smoke, live regression/load, signoff, and
audit commands needed after the target image is approved for deployment.
EOF
}

require_tool() {
  local tool="$1"
  if ! command -v "${tool}" >/dev/null 2>&1; then
    echo "missing required tool: ${tool}" >&2
    exit 2
  fi
}

latest_release_candidate() {
  find "${ROOT}/tmp" -maxdepth 1 -type f -name 'release-candidate-*.json' ! -name 'release-candidate-current-check-*.json' -printf '%T@ %p\n' 2>/dev/null \
    | sort -rn \
    | awk 'NR==1 {print $2}'
}

if [[ -z "${RELEASE_CANDIDATE_JSON}" ]]; then
  RELEASE_CANDIDATE_JSON="$(latest_release_candidate)"
fi

if [[ -z "${RELEASE_CANDIDATE_JSON}" || ! -f "${RELEASE_CANDIDATE_JSON}" ]]; then
  echo "release candidate JSON not found: ${RELEASE_CANDIDATE_JSON:-<empty>}" >&2
  usage
  exit 2
fi

require_tool docker
require_tool python3

RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" \
PUBLISH_PLAN_JSON="${PUBLISH_PLAN_JSON}" \
TARGET_IMAGE="${TARGET_IMAGE}" \
OUTPUT="${OUTPUT}" \
REPORT="${REPORT}" \
KUBE_CONTEXT="${KUBE_CONTEXT}" \
EXPECTED_CONTEXT="${EXPECTED_CONTEXT}" \
DATA_NAMESPACES="${DATA_NAMESPACES}" \
SHARED_REST_DEPLOYMENT="${SHARED_REST_DEPLOYMENT}" \
SHARED_REST_CONTAINER="${SHARED_REST_CONTAINER}" \
EXPECTED_GLOBAL_PROXY_IMAGE="${EXPECTED_GLOBAL_PROXY_IMAGE}" \
EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM}" \
PUBLIC_STATUS_URL="${PUBLIC_STATUS_URL}" \
BASE_URL="${BASE_URL}" \
URL="${URL}" \
AUTH_BEARER="${AUTH_BEARER}" \
AUTH_HEADER="${AUTH_HEADER}" \
APIKEY="${APIKEY}" \
REQUESTS="${REQUESTS}" \
CONCURRENCY="${CONCURRENCY}" \
python3 - <<'PY'
import hashlib
import json
import os
import shlex
import subprocess
from pathlib import Path


root = Path.cwd()
rc_path = Path(os.environ["RELEASE_CANDIDATE_JSON"])
publish_plan_path = Path(os.environ["PUBLISH_PLAN_JSON"])
rc = json.loads(rc_path.read_text())
publish_plan = json.loads(publish_plan_path.read_text()) if publish_plan_path.exists() else {}

target_image = os.environ["TARGET_IMAGE"] or publish_plan.get("target_image") or ""
if not target_image:
    raise SystemExit("TARGET_IMAGE is required, or PUBLISH_PLAN_JSON must contain target_image")

last = target_image.rsplit("/", 1)[-1]
if ":" not in last or "@" in target_image:
    raise SystemExit(f"TARGET_IMAGE must be an explicit tag reference: {target_image}")
target_tag = last.rsplit(":", 1)[-1]

source_image = rc.get("image", "")
expected_image_id = rc.get("image_id", "")
if not source_image or not expected_image_id:
    raise SystemExit(f"{rc_path} must contain image and image_id")
inspect = json.loads(subprocess.check_output(["docker", "image", "inspect", source_image], text=True))[0]
actual_image_id = inspect.get("Id", "")
if actual_image_id != expected_image_id:
    raise SystemExit(f"local image ID mismatch for {source_image}: expected {expected_image_id}, got {actual_image_id}")


def current_source_digest():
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
    return outer.hexdigest()


source_digest = rc.get("source_digest", "")
current_digest = current_source_digest()
if source_digest != current_digest:
    raise SystemExit(
        f"release candidate source digest is stale: rc={source_digest}, current={current_digest}. "
        "Run make release-candidate again before generating a rollout plan."
    )
rc_platform = rc.get("platform") or f"{rc.get('os', '')}/{rc.get('architecture', '')}"
expected_image_platform = os.environ["EXPECTED_IMAGE_PLATFORM"]
if expected_image_platform and rc_platform != expected_image_platform:
    raise SystemExit(
        f"release candidate platform mismatch: rc={rc_platform or '<missing>'}, "
        f"expected={expected_image_platform}. Run make release-candidate with PLATFORM={expected_image_platform}."
    )


def q(value):
    return shlex.quote(str(value))


def env_command(env, command):
    parts = [f"{key}={q(value)}" for key, value in env.items() if value not in (None, "")]
    parts.extend(command)
    return " ".join(parts)


def redact(value, placeholder):
    if value:
        return "<redacted>"
    return placeholder


namespaces = os.environ["DATA_NAMESPACES"].split()
kube_context = os.environ["KUBE_CONTEXT"]
expected_context = os.environ["EXPECTED_CONTEXT"] or kube_context or "<kube-context>"
global_proxy = os.environ["EXPECTED_GLOBAL_PROXY_IMAGE"] or "<global-proxy-image>"
public_status = os.environ["PUBLIC_STATUS_URL"] or "<platform-status-url>"
base_url = os.environ["BASE_URL"] or "https://host/p/<project-ref>/rest/v1"
load_url = os.environ["URL"] or ""
auth_bearer = redact(os.environ["AUTH_BEARER"], "<jwt>")
auth_header = redact(os.environ["AUTH_HEADER"], "")
apikey = redact(os.environ["APIKEY"], "")
deployment = os.environ["SHARED_REST_DEPLOYMENT"]
container = os.environ["SHARED_REST_CONTAINER"]
data_namespaces = " ".join(namespaces)

registry_check_json = f"tmp/registry-image-check-{target_tag}.json"
platform_readiness_log = f"tmp/platform-readiness-{target_tag}.txt"
platform_smoke_log = f"tmp/platform-shared-rest-smoke-{target_tag}.txt"
live_regression_log = "tmp/live-regression-prod.txt"
live_load_json = "tmp/live-load-summary.json"
live_signoff_log = "tmp/production-signoff-live.txt"

commands = []
commands.append({
    "phase": "publish",
    "mutates_external_state": True,
    "command": env_command({
        "TARGET_IMAGE": target_image,
        "RELEASE_CANDIDATE_JSON": str(rc_path),
        "CONFIRM_PUSH": "true",
        "EXPECTED_IMAGE_PLATFORM": expected_image_platform,
    }, ["make", "publish-candidate"]),
})
commands.append({
    "phase": "verify_registry",
    "mutates_external_state": False,
    "command": env_command({
        "IMAGE": target_image,
        "RELEASE_CANDIDATE_JSON": str(rc_path),
        "OUTPUT": registry_check_json,
    }, ["make", "registry-image-check"]),
})
for namespace in namespaces:
    kubectl = ["kubectl"]
    if kube_context:
        kubectl.extend(["--context", q(kube_context)])
    commands.append({
        "phase": "rollout",
        "namespace": namespace,
        "mutates_external_state": True,
        "command": " ".join(kubectl + [
            "-n", q(namespace),
            "set", "image",
            f"deployment/{q(deployment)}",
            f"{q(container)}={q(target_image)}",
        ]),
    })
for namespace in namespaces:
    kubectl = ["kubectl"]
    if kube_context:
        kubectl.extend(["--context", q(kube_context)])
    commands.append({
        "phase": "rollout_wait",
        "namespace": namespace,
        "mutates_external_state": False,
        "command": " ".join(kubectl + [
            "-n", q(namespace),
            "rollout", "status",
            f"deployment/{q(deployment)}",
            "--timeout=10m",
        ]),
    })
commands.append({
    "phase": "platform_readiness",
    "mutates_external_state": False,
    "command": env_command({
        "KUBE_CONTEXT": kube_context,
        "EXPECTED_CONTEXT": expected_context,
        "DATA_NAMESPACES": data_namespaces,
        "EXPECTED_SHARED_REST_IMAGE": target_image,
        "EXPECTED_GLOBAL_PROXY_IMAGE": global_proxy,
        "PUBLIC_STATUS_URL": public_status,
        "STRICT": "true",
        "OUTPUT": platform_readiness_log,
    }, ["./scripts/platform-readiness-check.sh"]),
})
commands.append({
    "phase": "platform_pod_smoke",
    "mutates_external_state": False,
    "command": env_command({
        "KUBE_CONTEXT": kube_context,
        "DATA_NAMESPACES": data_namespaces,
        "OUTPUT": platform_smoke_log,
    }, ["make", "platform-shared-rest-smoke"]),
})
live_env = {
    "BASE_URL": base_url,
    "AUTH_BEARER": auth_bearer,
    "AUTH_HEADER": auth_header,
    "APIKEY": apikey,
    "OUTPUT": live_regression_log,
}
commands.append({
    "phase": "live_regression",
    "mutates_external_state": False,
    "command": env_command(live_env, ["make", "live-regression"]),
})
commands.append({
    "phase": "live_load",
    "mutates_external_state": False,
    "command": env_command({
        "BASE_URL": base_url,
        "URL": load_url,
        "AUTH_BEARER": auth_bearer,
        "AUTH_HEADER": auth_header,
        "APIKEY": apikey,
        "REQUESTS": os.environ["REQUESTS"],
        "CONCURRENCY": os.environ["CONCURRENCY"],
        "LOAD_SUMMARY": live_load_json,
    }, ["make", "live-load"]),
})
commands.append({
    "phase": "live_production_signoff",
    "mutates_external_state": False,
    "command": env_command({
        "BASE_URL": base_url,
        "AUTH_BEARER": auth_bearer,
        "AUTH_HEADER": auth_header,
        "APIKEY": apikey,
        "KUBE_CONTEXT": kube_context,
        "EXPECTED_CONTEXT": expected_context,
        "DATA_NAMESPACES": data_namespaces,
        "EXPECTED_SHARED_REST_IMAGE": target_image,
        "EXPECTED_GLOBAL_PROXY_IMAGE": global_proxy,
        "PUBLIC_STATUS_URL": public_status,
        "OUTPUT": live_signoff_log,
    }, ["make", "production-signoff"]),
})
commands.append({
    "phase": "completion_audit",
    "mutates_external_state": False,
    "command": env_command({
        "RELEASE_CANDIDATE_JSON": str(rc_path),
        "REGISTRY_IMAGE_JSON": registry_check_json,
        "PLATFORM_READINESS_LOG": platform_readiness_log,
        "PLATFORM_SMOKE_LOG": platform_smoke_log,
        "LIVE_REGRESSION_LOG": live_regression_log,
        "LIVE_LOAD_JSON": live_load_json,
        "LIVE_SIGNOFF_LOG": live_signoff_log,
        "EXPECTED_PUBLISHED_IMAGE": target_image,
        "EXPECTED_PUBLISHED_TAG": target_tag,
        "EXPECTED_IMAGE_PLATFORM": expected_image_platform,
    }, ["make", "production-audit"]),
})

missing_inputs = []
if not kube_context:
    missing_inputs.append("KUBE_CONTEXT")
if not os.environ["EXPECTED_GLOBAL_PROXY_IMAGE"]:
    missing_inputs.append("EXPECTED_GLOBAL_PROXY_IMAGE")
if not os.environ["BASE_URL"]:
    missing_inputs.append("BASE_URL")
if not (os.environ["AUTH_BEARER"] or os.environ["AUTH_HEADER"] or os.environ["APIKEY"]):
    missing_inputs.append("AUTH_BEARER or AUTH_HEADER or APIKEY")

summary = {
    "dry_run": True,
    "release_candidate_json": str(rc_path),
    "source_image": source_image,
    "source_image_id": actual_image_id,
    "source_digest": source_digest,
    "current_source_digest": current_digest,
    "platform": rc_platform,
    "expected_platform": expected_image_platform,
    "target_image": target_image,
    "target_tag": target_tag,
    "data_namespaces": namespaces,
    "missing_inputs_for_live_execution": missing_inputs,
    "evidence_outputs": {
        "registry_image_json": registry_check_json,
        "platform_readiness_log": platform_readiness_log,
        "platform_smoke_log": platform_smoke_log,
        "live_regression_log": live_regression_log,
        "live_load_json": live_load_json,
        "live_signoff_log": live_signoff_log,
    },
    "commands": commands,
}
Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")

lines = [
    "# shared-rest Production Rollout And Signoff Plan",
    "",
    "- Dry run: `true`",
    f"- Release candidate: `{source_image}`",
    f"- Source image ID: `{actual_image_id}`",
    f"- Source digest: `{source_digest}`",
    f"- Current source digest: `{current_digest}`",
    f"- Platform: `{rc_platform}`",
    f"- Expected platform: `{expected_image_platform or '<not set>'}`",
    f"- Target image: `{target_image}`",
    f"- Namespaces: `{data_namespaces}`",
    "",
]
if missing_inputs:
    lines.extend([
        "## Missing Inputs",
        "",
    ])
    for item in missing_inputs:
        lines.append(f"- `{item}`")
    lines.append("")
lines.extend([
    "## Evidence Outputs",
    "",
])
for key, value in summary["evidence_outputs"].items():
    lines.append(f"- `{key}`: `{value}`")
lines.extend([
    "",
    "## Commands",
    "",
])
for item in commands:
    marker = "writes external state" if item["mutates_external_state"] else "read-only"
    lines.append(f"### {item['phase']}")
    lines.append("")
    lines.append(f"- Mode: `{marker}`")
    lines.append(f"- Command: `{item['command']}`")
    lines.append("")
lines.append("Run write phases only after explicit release approval. The final command must pass before the production goal can be marked complete.")
Path(os.environ["REPORT"]).write_text("\n".join(lines) + "\n")

print(f"production rollout plan written: output={os.environ['OUTPUT']} report={os.environ['REPORT']}")
PY
