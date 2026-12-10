#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
IMAGE="${IMAGE:-}"
RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON:-}"
OUTPUT="${OUTPUT:-}"
REPORT="${REPORT:-}"
SEVERITY="${SEVERITY:-HIGH,CRITICAL}"

mkdir -p "${ROOT}/tmp"

latest_release_candidate() {
  find "${ROOT}/tmp" -maxdepth 1 -type f -name 'release-candidate-*.json' ! -name 'release-candidate-current-check-*.json' -printf '%T@ %p\n' 2>/dev/null \
    | sort -rn \
    | awk 'NR==1 {print $2}'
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
value = json.loads(path.read_text())
for key in expr:
    value = value.get(key) if isinstance(value, dict) else None
    if value is None:
        raise SystemExit(1)
print(value)
PY
}

require_tool() {
  local tool="$1"
  if ! command -v "${tool}" >/dev/null 2>&1; then
    echo "missing required tool: ${tool}" >&2
    exit 2
  fi
}

tag_from_image() {
  python3 - "$1" <<'PY'
import sys
image = sys.argv[1]
last = image.rsplit("/", 1)[-1]
if ":" not in last or "@" in image:
    raise SystemExit("image must be an explicit tag reference")
print(last.rsplit(":", 1)[-1])
PY
}

require_tool trivy
require_tool python3

if [[ -z "${RELEASE_CANDIDATE_JSON}" ]]; then
  RELEASE_CANDIDATE_JSON="$(latest_release_candidate)"
fi

if [[ -z "${IMAGE}" ]]; then
  if [[ -z "${RELEASE_CANDIDATE_JSON}" || ! -f "${RELEASE_CANDIDATE_JSON}" ]]; then
    echo "IMAGE or RELEASE_CANDIDATE_JSON is required" >&2
    exit 2
  fi
  IMAGE="$(json_value "${RELEASE_CANDIDATE_JSON}" image)"
fi

tag="$(tag_from_image "${IMAGE}")"
OUTPUT="${OUTPUT:-${ROOT}/tmp/trivy-shared-rest-${tag}.json}"
REPORT="${REPORT:-${ROOT}/tmp/trivy-shared-rest-${tag}.txt}"

mkdir -p "$(dirname "${OUTPUT}")" "$(dirname "${REPORT}")"

trivy image --scanners vuln --severity "${SEVERITY}" --format json --output "${OUTPUT}" "${IMAGE}"
trivy image --scanners vuln --severity "${SEVERITY}" --format table --output "${REPORT}" "${IMAGE}"

OUTPUT="${OUTPUT}" IMAGE="${IMAGE}" SEVERITY="${SEVERITY}" python3 - <<'PY'
import json
import os
from collections import Counter
from pathlib import Path

data = json.loads(Path(os.environ["OUTPUT"]).read_text())
counts = Counter()
for result in data.get("Results") or []:
    for vuln in result.get("Vulnerabilities") or []:
        counts[vuln.get("Severity", "UNKNOWN")] += 1

total = sum(counts.values())
summary = ",".join(f"{key}:{counts[key]}" for key in sorted(counts)) if counts else "0"
print(f"security scan passed for {os.environ['IMAGE']}: severity={os.environ['SEVERITY']} findings={summary}")
if total:
    raise SystemExit(f"security scan found {total} vulnerabilities at requested severity")
PY
