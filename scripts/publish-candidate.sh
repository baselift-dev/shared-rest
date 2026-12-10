#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON:-}"
TARGET_IMAGE="${TARGET_IMAGE:-${PUBLISH_IMAGE:-}}"
CONFIRM_PUSH="${CONFIRM_PUSH:-false}"
ALLOW_LATEST="${ALLOW_LATEST:-false}"
VERIFY_AFTER_PUSH="${VERIFY_AFTER_PUSH:-true}"
EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM:-}"
OUTPUT="${OUTPUT:-${ROOT}/tmp/publish-candidate-plan.json}"
REPORT="${REPORT:-${ROOT}/tmp/publish-candidate-plan.md}"
REGISTRY_CHECK_OUTPUT="${REGISTRY_CHECK_OUTPUT:-${ROOT}/tmp/registry-image-check-published.json}"

mkdir -p "$(dirname "${OUTPUT}")" "$(dirname "${REPORT}")" "$(dirname "${REGISTRY_CHECK_OUTPUT}")"

usage() {
  cat >&2 <<'EOF'
usage:
  TARGET_IMAGE=registry/repository:tag scripts/publish-candidate.sh

Optional:
  RELEASE_CANDIDATE_JSON  Release candidate JSON. Defaults to latest tmp/release-candidate-*.json.
  TARGET_IMAGE            Registry image tag to create. Required unless PUBLISH_IMAGE is set.
  PUBLISH_IMAGE           Alias for TARGET_IMAGE.
  CONFIRM_PUSH            false by default. Set true to run docker tag + docker push.
  ALLOW_LATEST            false by default. Set true if TARGET_IMAGE tag may be latest.
  VERIFY_AFTER_PUSH       true by default. Runs registry-image-check after a confirmed push.
  EXPECTED_IMAGE_PLATFORM  Optional expected local image platform, e.g. linux/arm64.
  OUTPUT                  JSON plan/result path. Default: tmp/publish-candidate-plan.json.
  REPORT                  Markdown plan/result path. Default: tmp/publish-candidate-plan.md.
  REGISTRY_CHECK_OUTPUT   JSON registry check path after push. Default: tmp/registry-image-check-published.json.

The default mode is a dry-run plan. It does not push an image and does not
modify Kubernetes. Confirmed push mode only tags/pushes the local release
candidate image and optionally verifies the published tag exists in the registry.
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

require_tool docker
require_tool python3
require_tool sha256sum

if [[ -z "${RELEASE_CANDIDATE_JSON}" ]]; then
  RELEASE_CANDIDATE_JSON="$(latest_release_candidate)"
fi

if [[ -z "${RELEASE_CANDIDATE_JSON}" || ! -f "${RELEASE_CANDIDATE_JSON}" ]]; then
  echo "release candidate JSON not found: ${RELEASE_CANDIDATE_JSON:-<empty>}" >&2
  usage
  exit 2
fi

if [[ -z "${TARGET_IMAGE}" ]]; then
  echo "TARGET_IMAGE is required" >&2
  usage
  exit 2
fi

if [[ "${CONFIRM_PUSH}" != "true" && "${CONFIRM_PUSH}" != "false" ]]; then
  echo "CONFIRM_PUSH must be true or false" >&2
  exit 2
fi

if [[ "${ALLOW_LATEST}" != "true" && "${ALLOW_LATEST}" != "false" ]]; then
  echo "ALLOW_LATEST must be true or false" >&2
  exit 2
fi

if [[ "${VERIFY_AFTER_PUSH}" != "true" && "${VERIFY_AFTER_PUSH}" != "false" ]]; then
  echo "VERIFY_AFTER_PUSH must be true or false" >&2
  exit 2
fi

TARGET_IMAGE="${TARGET_IMAGE}" ALLOW_LATEST="${ALLOW_LATEST}" python3 - <<'PY'
import os
import sys

image = os.environ["TARGET_IMAGE"]
last = image.rsplit("/", 1)[-1]
if "@" in image:
    raise SystemExit("TARGET_IMAGE must be a tag, not a digest reference")
if ":" not in last:
    raise SystemExit("TARGET_IMAGE must include an explicit tag")
tag = last.rsplit(":", 1)[-1]
if not tag:
    raise SystemExit("TARGET_IMAGE tag is empty")
if tag == "latest" and os.environ["ALLOW_LATEST"] != "true":
    raise SystemExit("refusing to publish to latest without ALLOW_LATEST=true")
if "/" not in image:
    raise SystemExit("TARGET_IMAGE must include a registry/repository path")
if any(ch.isspace() for ch in image):
    raise SystemExit("TARGET_IMAGE must not contain whitespace")
PY

current_digest="$(source_digest)"

RC_JSON="${RELEASE_CANDIDATE_JSON}" TARGET_IMAGE="${TARGET_IMAGE}" CURRENT_SOURCE_DIGEST="${current_digest}" OUTPUT="${OUTPUT}" REPORT="${REPORT}" CONFIRM_PUSH="${CONFIRM_PUSH}" REGISTRY_CHECK_OUTPUT="${REGISTRY_CHECK_OUTPUT}" EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM}" python3 - <<'PY'
import json
import os
import subprocess
from pathlib import Path

rc_path = Path(os.environ["RC_JSON"])
rc = json.loads(rc_path.read_text())
local_image = rc.get("image")
expected_image_id = rc.get("image_id")
if not local_image:
    raise SystemExit(f"{rc_path} is missing image")
if not expected_image_id:
    raise SystemExit(f"{rc_path} is missing image_id")

inspect = json.loads(subprocess.check_output(["docker", "image", "inspect", local_image], text=True))[0]
actual_image_id = inspect.get("Id", "")
if actual_image_id != expected_image_id:
    raise SystemExit(
        f"local image ID mismatch for {local_image}: expected {expected_image_id}, got {actual_image_id}"
    )
actual_platform = f"{inspect.get('Os', '')}/{inspect.get('Architecture', '')}"
expected_platform = os.environ["EXPECTED_IMAGE_PLATFORM"]
if expected_platform and actual_platform != expected_platform:
    raise SystemExit(
        f"local image platform mismatch for {local_image}: expected {expected_platform}, got {actual_platform}"
    )

source_digest = rc.get("source_digest", "")
current_source_digest = os.environ["CURRENT_SOURCE_DIGEST"]
if source_digest != current_source_digest:
    raise SystemExit(
        f"release candidate source digest is stale: rc={source_digest}, current={current_source_digest}. "
        "Run make release-candidate again before publishing."
    )

target = os.environ["TARGET_IMAGE"]
commands = [
    ["docker", "tag", local_image, target],
    ["docker", "push", target],
]
if os.environ["CONFIRM_PUSH"] == "true":
    commands.append([
        "IMAGE=" + target,
        "RELEASE_CANDIDATE_JSON=" + str(rc_path),
        "OUTPUT=" + os.environ["REGISTRY_CHECK_OUTPUT"],
        "./scripts/registry-image-check.sh",
    ])

summary = {
    "dry_run": os.environ["CONFIRM_PUSH"] != "true",
    "confirmed_push": os.environ["CONFIRM_PUSH"] == "true",
    "release_candidate_json": str(rc_path),
    "source_image": local_image,
    "source_image_id": actual_image_id,
    "source_digest": source_digest,
    "current_source_digest": current_source_digest,
    "platform": actual_platform,
    "expected_platform": expected_platform,
    "tag": rc.get("tag", ""),
    "target_image": target,
    "registry_check_output": os.environ["REGISTRY_CHECK_OUTPUT"],
    "commands": commands,
    "next_required_gates": [
        "verify the target image exists with scripts/registry-image-check.sh",
        "roll out the target image to each shared-rest shard deployment",
        "run make platform-readiness-strict with EXPECTED_SHARED_REST_IMAGE pinned to the target image",
        "run make platform-shared-rest-smoke against the rolled out image",
        "run make live-regression against a project REST endpoint",
        "run make live-load against the same live endpoint",
        "run make production-signoff with the deployed image tags and live endpoint",
    ],
}
Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")

def shell_join(parts):
    return " ".join("'" + p.replace("'", "'\\''") + "'" if any(c.isspace() for c in p) else p for p in parts)

report = [
    "# shared-rest Candidate Publish Plan",
    "",
    f"- Dry run: `{str(summary['dry_run']).lower()}`",
    f"- Source image: `{summary['source_image']}`",
    f"- Source image ID: `{summary['source_image_id']}`",
    f"- Source digest: `{summary['source_digest']}`",
    f"- Current source digest: `{summary['current_source_digest']}`",
    f"- Platform: `{summary['platform']}`",
    f"- Expected platform: `{summary['expected_platform'] or '<not set>'}`",
    f"- Target image: `{summary['target_image']}`",
    f"- Release candidate JSON: `{summary['release_candidate_json']}`",
    "",
    "## Commands",
    "",
]
for command in commands:
    report.append(f"- `{shell_join(command)}`")
report.extend([
    "",
    "## Next Gates",
    "",
])
for index, gate in enumerate(summary["next_required_gates"], 1):
    report.append(f"{index}. {gate}")
report.append("")
Path(os.environ["REPORT"]).write_text("\n".join(report))
PY

if [[ "${CONFIRM_PUSH}" == "true" ]]; then
  source_image="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["image"])' "${RELEASE_CANDIDATE_JSON}")"
  echo "tagging ${source_image} as ${TARGET_IMAGE}"
  docker tag "${source_image}" "${TARGET_IMAGE}"
  echo "pushing ${TARGET_IMAGE}"
  docker push "${TARGET_IMAGE}"
  if [[ "${VERIFY_AFTER_PUSH}" == "true" ]]; then
    echo "verifying published image ${TARGET_IMAGE}"
    IMAGE="${TARGET_IMAGE}" RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" OUTPUT="${REGISTRY_CHECK_OUTPUT}" "${ROOT}/scripts/registry-image-check.sh"
  fi
else
  echo "dry-run publish plan written: ${OUTPUT}"
  echo "dry-run publish report written: ${REPORT}"
fi
