#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TAG="${TAG:-rc-$(date -u +%Y%m%d%H%M%S)}"
IMAGE="${IMAGE:-shared-rest:${TAG}}"
OUTPUT="${OUTPUT:-${ROOT}/tmp/release-candidate-${TAG}.json}"
REPORT="${REPORT:-${ROOT}/tmp/release-candidate-${TAG}.md}"
RUN_CONTAINER_SMOKE="${RUN_CONTAINER_SMOKE:-true}"
PLATFORM="${PLATFORM:-${TARGET_PLATFORM:-}}"
EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM:-${PLATFORM:-}}"

mkdir -p "${ROOT}/tmp"

require_tool() {
  local tool="$1"
  if ! command -v "${tool}" >/dev/null 2>&1; then
    echo "missing required tool: ${tool}" >&2
    exit 2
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

created="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
revision="$(git -C "${ROOT}" rev-parse --short=12 HEAD 2>/dev/null || true)"
if [[ -z "${revision}" ]]; then
  revision="source-sha256:$(source_digest)"
fi
src_digest="$(source_digest)"
build_log="${ROOT}/tmp/release-candidate-${TAG}.docker-build.log"
smoke_log="${ROOT}/tmp/release-candidate-${TAG}.container-smoke.log"

build_args=()
if [[ -n "${PLATFORM}" ]]; then
  build_args+=(--platform "${PLATFORM}")
fi

if [[ -n "${PLATFORM}" ]]; then
  echo "building release candidate image ${IMAGE} for ${PLATFORM}"
else
  echo "building release candidate image ${IMAGE}"
fi
docker build "${build_args[@]}" \
  --build-arg "VERSION=${TAG}" \
  --build-arg "REVISION=${revision}" \
  --build-arg "CREATED=${created}" \
  -t "${IMAGE}" \
  "${ROOT}" 2>&1 | tee "${build_log}"

smoke_status="skipped"
if [[ "${RUN_CONTAINER_SMOKE}" == "true" ]]; then
  echo "running container smoke for ${IMAGE}"
  smoke_port="$(pick_free_port)"
  if IMAGE="${IMAGE}" PLATFORM="${PLATFORM}" NAME="shared-rest-rc-smoke-$$" PORT="${smoke_port}" "${ROOT}/scripts/container-smoke.sh" 2>&1 | tee "${smoke_log}"; then
    smoke_status="passed"
  else
    smoke_status="failed"
  fi
  if [[ "${smoke_status}" == "failed" ]]; then
    echo "container smoke failed; see ${smoke_log}" >&2
    exit 1
  fi
else
  : >"${smoke_log}"
fi

IMAGE="${IMAGE}" TAG="${TAG}" CREATED="${created}" REVISION="${revision}" SOURCE_DIGEST="${src_digest}" OUTPUT="${OUTPUT}" REPORT="${REPORT}" BUILD_LOG="${build_log}" SMOKE_LOG="${smoke_log}" SMOKE_STATUS="${smoke_status}" PLATFORM="${PLATFORM}" EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM}" python3 - <<'PY'
import json
import os
import subprocess
from pathlib import Path

image = os.environ["IMAGE"]
inspect = json.loads(subprocess.check_output(["docker", "image", "inspect", image], text=True))[0]
config = inspect.get("Config") or {}
labels = config.get("Labels") or {}
actual_platform = f"{inspect.get('Os', '')}/{inspect.get('Architecture', '')}"
expected_platform = os.environ["EXPECTED_IMAGE_PLATFORM"]
platform_matches_expected = bool(not expected_platform or actual_platform == expected_platform)
summary = {
    "image": image,
    "tag": os.environ["TAG"],
    "created": os.environ["CREATED"],
    "revision": os.environ["REVISION"],
    "source_digest": os.environ["SOURCE_DIGEST"],
    "image_id": inspect.get("Id", ""),
    "repo_tags": inspect.get("RepoTags") or [],
    "repo_digests": inspect.get("RepoDigests") or [],
    "architecture": inspect.get("Architecture", ""),
    "os": inspect.get("Os", ""),
    "platform": actual_platform,
    "requested_platform": os.environ["PLATFORM"],
    "expected_platform": expected_platform,
    "platform_matches_expected": platform_matches_expected,
    "size_bytes": inspect.get("Size", 0),
    "user": config.get("User", ""),
    "entrypoint": config.get("Entrypoint") or [],
    "exposed_ports": sorted((config.get("ExposedPorts") or {}).keys()),
    "labels": {k: labels[k] for k in sorted(labels)},
    "container_smoke": os.environ["SMOKE_STATUS"],
    "build_log": os.environ["BUILD_LOG"],
    "container_smoke_log": os.environ["SMOKE_LOG"],
    "next_required_live_gates": [
        "publish image to registry",
        "roll out the published image to each shared-rest shard deployment",
        "run platform-readiness-strict pinned to the new image tag",
        "run platform-shared-rest-smoke against the new image",
        "run live-regression against a project REST base URL with auth",
        "run live-load against the same deployed data plane",
        "run production-signoff with the deployed image tags and live endpoint",
    ],
}
Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
if not platform_matches_expected:
    raise SystemExit(
        f"release candidate platform mismatch: expected {expected_platform}, got {actual_platform}"
    )

report = f"""# shared-rest Release Candidate

- Image: `{summary['image']}`
- Image ID: `{summary['image_id']}`
- Source digest: `{summary['source_digest']}`
- Revision: `{summary['revision']}`
- Created: `{summary['created']}`
- OS/arch: `{summary['os']}/{summary['architecture']}`
- Platform: `{summary['platform']}`
- Requested platform: `{summary['requested_platform'] or '<default>'}`
- Expected platform: `{summary['expected_platform'] or '<not set>'}`
- Platform matches expected: `{str(summary['platform_matches_expected']).lower()}`
- Size bytes: `{summary['size_bytes']}`
- User: `{summary['user']}`
- Entrypoint: `{summary['entrypoint']}`
- Exposed ports: `{summary['exposed_ports']}`
- Container smoke: `{summary['container_smoke']}`

## Logs

- Docker build log: `{summary['build_log']}`
- Container smoke log: `{summary['container_smoke_log']}`

## Required Live Gates Before Production Complete

1. Publish this image to the registry.
2. Roll out the published image to each shared-rest shard deployment.
3. Run `make platform-readiness-strict` with `EXPECTED_SHARED_REST_IMAGE` pinned to the new image tag.
4. Run `make platform-shared-rest-smoke` against the new image.
5. Run `make live-regression` against a project REST base URL with auth.
6. Run `make live-load` against the same deployed data plane.
7. Run `make production-signoff` with the deployed image tags and live endpoint.
"""
Path(os.environ["REPORT"]).write_text(report)
PY

echo "release candidate summary: ${OUTPUT}"
echo "release candidate report: ${REPORT}"
