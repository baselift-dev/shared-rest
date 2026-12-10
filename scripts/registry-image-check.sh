#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
IMAGE="${IMAGE:-${EXPECTED_SHARED_REST_IMAGE:-}}"
METHOD="${METHOD:-auto}"
OUTPUT="${OUTPUT:-${ROOT}/tmp/registry-image-check.json}"
RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON:-}"
EXPECT_TAG="${EXPECT_TAG:-}"
EXPECT_DIGEST="${EXPECT_DIGEST:-}"

mkdir -p "$(dirname "${OUTPUT}")"

usage() {
  cat >&2 <<'EOF'
usage:
  IMAGE=registry/repository:tag scripts/registry-image-check.sh

Optional:
  EXPECTED_SHARED_REST_IMAGE  Used when IMAGE is not set.
  METHOD                      auto, aws-ecr, or docker-manifest. Default: auto.
  OUTPUT                      JSON summary path. Default: tmp/registry-image-check.json.
  RELEASE_CANDIDATE_JSON      Optional local release candidate JSON to include in the report.
  EXPECT_TAG                  Optional tag expected on IMAGE.
  EXPECT_DIGEST               Optional registry manifest digest, e.g. sha256:...

This script is read-only. It verifies that a published image reference exists.
For AWS ECR images, it uses aws ecr describe-images. For other registries, it
falls back to docker manifest inspect.
EOF
}

require_tool() {
  local tool="$1"
  if ! command -v "${tool}" >/dev/null 2>&1; then
    echo "missing required tool: ${tool}" >&2
    exit 2
  fi
}

if [[ -z "${IMAGE}" ]]; then
  usage
  exit 2
fi

if [[ -n "${EXPECT_TAG}" && "${IMAGE}" != *":${EXPECT_TAG}" && "${IMAGE}" != *":${EXPECT_TAG}@sha256:"* ]]; then
  echo "IMAGE does not end with expected tag ${EXPECT_TAG}: ${IMAGE}" >&2
  exit 1
fi

parse_ecr() {
  python3 - "$IMAGE" <<'PY'
import re
import sys
image = sys.argv[1]
pattern = re.compile(r"^(?P<account>\d+)\.dkr\.ecr\.(?P<region>[a-z0-9-]+)\.amazonaws\.com/(?P<repo>[^@:]+(?:/[^@:]+)*)(?:(?::(?P<tag>[^@]+))|(?:@(?P<digest>sha256:[0-9a-fA-F]+)))?$")
m = pattern.match(image)
if not m:
    raise SystemExit(1)
print("\t".join([
    m.group("account") or "",
    m.group("region") or "",
    m.group("repo") or "",
    m.group("tag") or "",
    m.group("digest") or "",
]))
PY
}

write_ecr_summary() {
  local account="$1"
  local region="$2"
  local repo="$3"
  local tag="$4"
  local digest="$5"
  require_tool aws
  local image_id_args=()
  if [[ -n "${digest}" ]]; then
    image_id_args=(imageDigest="${digest}")
  elif [[ -n "${tag}" ]]; then
    image_id_args=(imageTag="${tag}")
  else
    echo "ECR image must include tag or digest: ${IMAGE}" >&2
    exit 2
  fi
  local raw
  raw="$(mktemp)"
  local err
  err="$(mktemp)"
  if ! aws ecr describe-images \
    --region "${region}" \
    --registry-id "${account}" \
    --repository-name "${repo}" \
    --image-ids "${image_id_args[@]}" >"${raw}" 2>"${err}"; then
    IMAGE="${IMAGE}" METHOD_USED="aws-ecr" REGION="${region}" ACCOUNT="${account}" REPO="${repo}" ERROR_PATH="${err}" OUTPUT="${OUTPUT}" python3 - <<'PY'
import json
import os
from pathlib import Path

summary = {
    "image": os.environ["IMAGE"],
    "method": os.environ["METHOD_USED"],
    "exists": False,
    "registry_id": os.environ["ACCOUNT"],
    "region": os.environ["REGION"],
    "repository": os.environ["REPO"],
    "error": Path(os.environ["ERROR_PATH"]).read_text().strip(),
}
Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
PY
    cat "${err}" >&2
    rm -f "${raw}" "${err}"
    exit 1
  fi
  rm -f "${err}"

  IMAGE="${IMAGE}" METHOD_USED="aws-ecr" REGION="${region}" ACCOUNT="${account}" REPO="${repo}" RC_JSON="${RELEASE_CANDIDATE_JSON}" EXPECT_DIGEST="${EXPECT_DIGEST}" RAW="${raw}" OUTPUT="${OUTPUT}" python3 - <<'PY'
import json
import os
from pathlib import Path

raw = json.load(open(os.environ["RAW"]))
details = raw.get("imageDetails") or []
if not details:
    raise SystemExit("image not found")
detail = details[0]
digest = detail.get("imageDigest", "")
rc = None
if os.environ.get("RC_JSON"):
    rc = json.load(open(os.environ["RC_JSON"]))
summary = {
    "image": os.environ["IMAGE"],
    "method": os.environ["METHOD_USED"],
    "exists": True,
    "registry_id": os.environ["ACCOUNT"],
    "region": os.environ["REGION"],
    "repository": os.environ["REPO"],
    "image_digest": digest,
    "image_tags": sorted(detail.get("imageTags") or []),
    "image_size_bytes": detail.get("imageSizeInBytes"),
    "image_pushed_at": str(detail.get("imagePushedAt", "")),
    "image_scan_status": detail.get("imageScanStatus") or {},
    "release_candidate": rc,
}
expected = os.environ.get("EXPECT_DIGEST")
if expected and digest != expected:
    summary["digest_match"] = False
    Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
    raise SystemExit(f"digest mismatch: expected {expected}, got {digest}")
summary["digest_match"] = True if expected else None
Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
PY
  rm -f "${raw}"
}

write_docker_manifest_summary() {
  require_tool docker
  local raw
  raw="$(mktemp)"
  local err
  err="$(mktemp)"
  if ! docker manifest inspect "${IMAGE}" >"${raw}" 2>"${err}"; then
    IMAGE="${IMAGE}" METHOD_USED="docker-manifest" ERROR_PATH="${err}" OUTPUT="${OUTPUT}" python3 - <<'PY'
import json
import os
from pathlib import Path

summary = {
    "image": os.environ["IMAGE"],
    "method": os.environ["METHOD_USED"],
    "exists": False,
    "error": Path(os.environ["ERROR_PATH"]).read_text().strip(),
}
Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
PY
    cat "${err}" >&2
    rm -f "${raw}" "${err}"
    exit 1
  fi
  rm -f "${err}"
  IMAGE="${IMAGE}" METHOD_USED="docker-manifest" RC_JSON="${RELEASE_CANDIDATE_JSON}" EXPECT_DIGEST="${EXPECT_DIGEST}" RAW="${raw}" OUTPUT="${OUTPUT}" python3 - <<'PY'
import hashlib
import json
import os
from pathlib import Path

raw_text = Path(os.environ["RAW"]).read_text()
manifest = json.loads(raw_text)
computed = "sha256:" + hashlib.sha256(raw_text.encode()).hexdigest()
rc = None
if os.environ.get("RC_JSON"):
    rc = json.load(open(os.environ["RC_JSON"]))
summary = {
    "image": os.environ["IMAGE"],
    "method": os.environ["METHOD_USED"],
    "exists": True,
    "manifest_digest_estimate": computed,
    "schema_version": manifest.get("schemaVersion"),
    "media_type": manifest.get("mediaType", ""),
    "platforms": [
        item.get("platform") or {}
        for item in (manifest.get("manifests") or [])
    ],
    "release_candidate": rc,
}
expected = os.environ.get("EXPECT_DIGEST")
if expected and computed != expected:
    summary["digest_match"] = False
    Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
    raise SystemExit(f"digest mismatch: expected {expected}, got {computed}")
summary["digest_match"] = True if expected else None
Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
PY
  rm -f "${raw}"
}

if [[ "${METHOD}" == "aws-ecr" || "${METHOD}" == "auto" ]]; then
  if parsed="$(parse_ecr 2>/dev/null)"; then
    IFS=$'\t' read -r account region repo tag digest <<<"${parsed}"
    write_ecr_summary "${account}" "${region}" "${repo}" "${tag}" "${digest}"
    echo "registry image check passed: ${OUTPUT}"
    exit 0
  fi
  if [[ "${METHOD}" == "aws-ecr" ]]; then
    echo "IMAGE is not an AWS ECR reference: ${IMAGE}" >&2
    exit 2
  fi
fi

if [[ "${METHOD}" == "docker-manifest" || "${METHOD}" == "auto" ]]; then
  write_docker_manifest_summary
  echo "registry image check passed: ${OUTPUT}"
  exit 0
fi

echo "unsupported METHOD=${METHOD}; expected auto, aws-ecr, or docker-manifest" >&2
exit 2
