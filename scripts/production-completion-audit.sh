#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUTPUT="${OUTPUT:-${ROOT}/tmp/production-completion-audit.json}"
REPORT="${REPORT:-${ROOT}/tmp/production-completion-audit.md}"
RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON:-}"
REGISTRY_IMAGE_JSON_EXPLICIT="${REGISTRY_IMAGE_JSON+x}"
REGISTRY_IMAGE_JSON="${REGISTRY_IMAGE_JSON:-${ROOT}/tmp/registry-image-check-prod-current.json}"
LOCAL_SIGNOFF_LOG="${LOCAL_SIGNOFF_LOG:-${ROOT}/tmp/production-signoff-local.txt}"
UPSTREAM_WAI_LOG="${UPSTREAM_WAI_LOG:-${ROOT}/tmp/upstream-wai-full.latest.log}"
SECURITY_SCAN_JSON_EXPLICIT="${SECURITY_SCAN_JSON+x}"
SECURITY_SCAN_JSON="${SECURITY_SCAN_JSON:-${ROOT}/tmp/trivy-shared-rest-prod-current.json}"
PLATFORM_READINESS_LOG_EXPLICIT="${PLATFORM_READINESS_LOG+x}"
PLATFORM_READINESS_LOG="${PLATFORM_READINESS_LOG:-${ROOT}/tmp/platform-readiness-prod-strict.txt}"
PLATFORM_SMOKE_LOG_EXPLICIT="${PLATFORM_SMOKE_LOG+x}"
PLATFORM_SMOKE_LOG="${PLATFORM_SMOKE_LOG:-${ROOT}/tmp/platform-shared-rest-smoke-prod.txt}"
LIVE_REGRESSION_LOG="${LIVE_REGRESSION_LOG:-${ROOT}/tmp/live-regression-prod.txt}"
LIVE_LOAD_JSON="${LIVE_LOAD_JSON:-${ROOT}/tmp/live-load-summary.json}"
LIVE_SIGNOFF_LOG="${LIVE_SIGNOFF_LOG:-${ROOT}/tmp/production-signoff-live.txt}"
EXPECTED_PUBLISHED_IMAGE="${EXPECTED_PUBLISHED_IMAGE:-${EXPECTED_SHARED_REST_IMAGE:-}}"
EXPECTED_PUBLISHED_TAG="${EXPECTED_PUBLISHED_TAG:-}"
EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM:-}"

mkdir -p "$(dirname "${OUTPUT}")"

if [[ -z "${RELEASE_CANDIDATE_JSON}" ]]; then
  RELEASE_CANDIDATE_JSON="$(find "${ROOT}/tmp" -maxdepth 1 -type f -name 'release-candidate-*.json' ! -name 'release-candidate-current-check-*.json' -printf '%T@ %p\n' 2>/dev/null | sort -rn | awk 'NR==1 {print $2}')"
fi

RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" \
REGISTRY_IMAGE_JSON="${REGISTRY_IMAGE_JSON}" \
REGISTRY_IMAGE_JSON_EXPLICIT="${REGISTRY_IMAGE_JSON_EXPLICIT}" \
LOCAL_SIGNOFF_LOG="${LOCAL_SIGNOFF_LOG}" \
UPSTREAM_WAI_LOG="${UPSTREAM_WAI_LOG}" \
SECURITY_SCAN_JSON="${SECURITY_SCAN_JSON}" \
SECURITY_SCAN_JSON_EXPLICIT="${SECURITY_SCAN_JSON_EXPLICIT}" \
PLATFORM_READINESS_LOG="${PLATFORM_READINESS_LOG}" \
PLATFORM_READINESS_LOG_EXPLICIT="${PLATFORM_READINESS_LOG_EXPLICIT}" \
PLATFORM_SMOKE_LOG="${PLATFORM_SMOKE_LOG}" \
PLATFORM_SMOKE_LOG_EXPLICIT="${PLATFORM_SMOKE_LOG_EXPLICIT}" \
LIVE_REGRESSION_LOG="${LIVE_REGRESSION_LOG}" \
LIVE_LOAD_JSON="${LIVE_LOAD_JSON}" \
LIVE_SIGNOFF_LOG="${LIVE_SIGNOFF_LOG}" \
EXPECTED_PUBLISHED_IMAGE="${EXPECTED_PUBLISHED_IMAGE}" \
EXPECTED_PUBLISHED_TAG="${EXPECTED_PUBLISHED_TAG}" \
EXPECTED_IMAGE_PLATFORM="${EXPECTED_IMAGE_PLATFORM}" \
OUTPUT="${OUTPUT}" \
REPORT="${REPORT}" \
python3 - <<'PY'
import json
import os
import re
import hashlib
from datetime import datetime, timezone
from pathlib import Path


def read_text(path):
    p = Path(path)
    if not path or not p.exists():
        return None
    return p.read_text(errors="replace")


def read_json(path):
    p = Path(path)
    if not path or not p.exists():
        return None
    return json.loads(p.read_text())


def tagged_evidence_path(env_name, explicit_env_name, tag, filename):
    path = os.environ[env_name]
    if os.environ.get(explicit_env_name):
        return path
    if not tag:
        return path
    candidate = Path.cwd() / "tmp" / filename.format(tag=tag)
    if candidate.exists():
        return str(candidate)
    return path


def skip_reason_from_text(text):
    if not text:
        return None
    for line in text.splitlines():
        if line.startswith("reason="):
            return line[len("reason="):].strip()
    lines = [line.strip() for line in text.splitlines() if line.strip()]
    if len(lines) >= 2 and lines[0].startswith("SKIP "):
        return lines[1]
    return None


def source_digest_from_text(text):
    if not text:
        return None
    match = re.search(r"(?:^|\s)source_digest=([0-9a-f]{64})(?:\s|$)", text, re.MULTILINE)
    if not match:
        return None
    return match.group(1)


def trivy_vulnerability_summary(data):
    counts = {}
    for result in (data or {}).get("Results") or []:
        for vuln in result.get("Vulnerabilities") or []:
            severity = vuln.get("Severity") or "UNKNOWN"
            counts[severity] = counts.get(severity, 0) + 1
    return counts


def trivy_label(data, key):
    metadata = (data or {}).get("Metadata") or {}
    image_config = metadata.get("ImageConfig") or {}
    config = image_config.get("config") or image_config.get("Config") or {}
    return (config.get("Labels") or {}).get(key, "")


checks = []


def current_source_digest():
    root = Path.cwd()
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
        rel = path.relative_to(root).as_posix()
        outer.update(f"{digest}  {rel}\n".encode())
    return outer.hexdigest()


def add(name, passed, evidence, requirement):
    checks.append({
        "name": name,
        "passed": bool(passed),
        "evidence": evidence,
        "requirement": requirement,
    })


rc_path = os.environ["RELEASE_CANDIDATE_JSON"]
rc = read_json(rc_path)
current_digest = current_source_digest()
expected_image_platform = os.environ["EXPECTED_IMAGE_PLATFORM"]
tag_hint = os.environ["EXPECTED_PUBLISHED_TAG"] or ((rc or {}).get("tag", ""))
rc_tag = (rc or {}).get("tag", "")
expected_tag = os.environ["EXPECTED_PUBLISHED_TAG"] or rc_tag
expected_image = os.environ["EXPECTED_PUBLISHED_IMAGE"]
target_image = expected_image
if rc:
    rc_source_digest = rc.get("source_digest")
    rc_platform = rc.get("platform") or f"{rc.get('os', '')}/{rc.get('architecture', '')}"
    rc_platform_ok = bool(not expected_image_platform or rc_platform == expected_image_platform)
    add(
        "release_candidate",
        rc.get("container_smoke") == "passed"
        and rc.get("user") == "nonroot:nonroot"
        and "3000/tcp" in (rc.get("exposed_ports") or [])
        and rc_source_digest == current_digest
        and rc_platform_ok,
        f"{rc_path}: image={rc.get('image')} image_id={rc.get('image_id')} smoke={rc.get('container_smoke')} user={rc.get('user')} platform={rc_platform or '<missing>'} expected_platform={expected_image_platform or '<not set>'} platform_match={rc_platform_ok} source_digest={rc_source_digest} current_source_digest={current_digest}",
        "A local release candidate image exists, matches current runtime/build inputs and expected platform, runs as nonroot, exposes port 3000, and passes container smoke.",
    )
else:
    add("release_candidate", False, f"missing {rc_path}", "A local release candidate image summary is required.")

wai_path = os.environ["UPSTREAM_WAI_LOG"]
wai_text = read_text(wai_path)
if wai_text:
    m = re.search(r"(\d+)\s+examples,\s+0\s+failures,\s+(\d+)\s+pending", wai_text)
    wai_digest = source_digest_from_text(wai_text)
    wai_digest_ok = wai_digest == current_digest
    add(
        "full_upstream_wai",
        bool(m) and wai_digest_ok,
        f"{wai_path}: {m.group(0) if m else 'missing 0-failure summary'} source_digest={wai_digest or '<missing>'} current_source_digest={current_digest} digest_match={wai_digest_ok}",
        "Full upstream Haskell/WAI suite must have zero failures and match the current source digest.",
    )
else:
    add("full_upstream_wai", False, f"missing {wai_path}", "Full upstream Haskell/WAI log is required.")

security_path = tagged_evidence_path(
    "SECURITY_SCAN_JSON",
    "SECURITY_SCAN_JSON_EXPLICIT",
    tag_hint,
    "trivy-shared-rest-{tag}.json",
)
security = read_json(security_path)
if security:
    vuln_counts = trivy_vulnerability_summary(security)
    finding_total = sum(vuln_counts.values())
    artifact = security.get("ArtifactName", "")
    version_label = trivy_label(security, "org.opencontainers.image.version")
    revision_label = trivy_label(security, "org.opencontainers.image.revision")
    tag_match = bool(not expected_tag or expected_tag in artifact or version_label == expected_tag)
    digest_match = bool(revision_label == f"source-sha256:{current_digest}")
    add(
        "security_vulnerability_scan",
        finding_total == 0 and tag_match and digest_match,
        f"{security_path}: findings={vuln_counts or 0} artifact={artifact or '<missing>'} version={version_label or '<missing>'} revision={revision_label or '<missing>'} tag_match={tag_match} digest_match={digest_match}",
        "The target image must have a HIGH/CRITICAL vulnerability scan with zero findings and matching release tag/source digest labels.",
    )
else:
    add("security_vulnerability_scan", False, f"missing {security_path}", "A HIGH/CRITICAL vulnerability scan JSON is required.")

local_path = os.environ["LOCAL_SIGNOFF_LOG"]
local_text = read_text(local_path)
local_digest = source_digest_from_text(local_text)
local_summary_ok = bool(local_text and "summary: mode=local failures=0" in local_text)
local_digest_ok = local_digest == current_digest
add(
    "local_production_signoff",
    local_summary_ok and local_digest_ok,
    f"{local_path}: {'summary: mode=local failures=0' if local_summary_ok else 'missing passing summary'} source_digest={local_digest or '<missing>'} current_source_digest={current_digest} digest_match={local_digest_ok}",
    "Local production signoff must pass with failures=0 and match the current source digest.",
)

reg_path = tagged_evidence_path(
    "REGISTRY_IMAGE_JSON",
    "REGISTRY_IMAGE_JSON_EXPLICIT",
    tag_hint,
    "registry-image-check-{tag}.json",
)
reg = read_json(reg_path)
if reg:
    image = reg.get("image", "")
    if not target_image:
        target_image = image
    tag_ok = True
    if expected_tag:
        tag_ok = image.endswith(":" + expected_tag) or (":" + expected_tag + "@sha256:") in image
    image_ok = True if not expected_image else image == expected_image
    add(
        "registry_published_image",
        reg.get("exists") is True and image_ok and tag_ok,
        f"{reg_path}: exists={reg.get('exists')} image={image} digest={reg.get('image_digest') or reg.get('manifest_digest_estimate')} expected_image={expected_image or '<not set>'} expected_tag={expected_tag or '<not set>'}",
        "The published registry image must exist and match the expected release candidate tag or explicitly expected image.",
    )
else:
    add("registry_published_image", False, f"missing {reg_path}", "Registry image check JSON is required.")

platform_path = tagged_evidence_path(
    "PLATFORM_READINESS_LOG",
    "PLATFORM_READINESS_LOG_EXPLICIT",
    tag_hint,
    "platform-readiness-{tag}.txt",
)
platform_text = read_text(platform_path)
expected_platform_marker = os.environ["EXPECTED_PUBLISHED_IMAGE"] or (os.environ["EXPECTED_PUBLISHED_TAG"] or ((rc or {}).get("tag", "")))
platform_summary_ok = bool(platform_text and "summary: warnings=0 failures=0" in platform_text)
platform_image_ok = True
platform_actual_images = []
if expected_platform_marker:
    platform_image_ok = False
    if platform_text:
        for line in platform_text.splitlines():
            if not line.startswith("INFO: deployment ") or "/shared-rest " not in line:
                continue
            match = re.search(r" images=([^ ]+)", line)
            if match:
                platform_actual_images.extend(image for image in match.group(1).split(",") if image)
        platform_image_ok = bool(platform_actual_images) and all(
            expected_platform_marker in image for image in platform_actual_images
        )
add(
    "platform_readiness_strict",
    platform_summary_ok and platform_image_ok,
    f"{platform_path}: {'summary: warnings=0 failures=0' if platform_summary_ok else 'missing strict passing summary'} expected_marker={expected_platform_marker or '<not set>'} actual_images={platform_actual_images or '<none>'} marker_match={platform_image_ok}",
    "Strict platform readiness must pass with zero warnings and zero failures for the target image.",
)

smoke_path = tagged_evidence_path(
    "PLATFORM_SMOKE_LOG",
    "PLATFORM_SMOKE_LOG_EXPLICIT",
    tag_hint,
    "platform-shared-rest-smoke-{tag}.txt",
)
smoke_text = read_text(smoke_path)
smoke_summary = None
if smoke_text:
    smoke_match = re.search(r"summary: failures=\d+", smoke_text)
    smoke_summary = smoke_match.group(0) if smoke_match else None
add(
    "platform_shared_rest_smoke",
    bool(smoke_text and "summary: failures=0" in smoke_text),
    f"{smoke_path}: {smoke_summary or 'missing smoke summary'}",
    "Deployed shared-rest pod endpoint smoke must pass for /health, /ready, /live, and /metrics.",
)

live_reg_path = os.environ["LIVE_REGRESSION_LOG"]
live_reg_text = read_text(live_reg_path)
live_reg_passed = bool(live_reg_text and "live data-plane regression passed for" in live_reg_text)
live_reg_reason = skip_reason_from_text(live_reg_text)
add(
    "live_data_plane_regression",
    live_reg_passed,
    f"{live_reg_path}: {'passed summary found' if live_reg_passed else 'missing passing summary'}{'; reason=' + live_reg_reason if (not live_reg_passed and live_reg_reason) else ''}",
    "Read-only live data-plane regression must pass against the post-rollout project REST endpoint.",
)

load_path = os.environ["LIVE_LOAD_JSON"]
load = read_json(load_path)
if load:
    completed = load.get("completed")
    requests = load.get("requests")
    p95 = float(load.get("p95_seconds") or 0)
    p99 = float(load.get("p99_seconds") or 0)
    p95_max = float(load.get("p95_max_seconds") or 0)
    p99_max = float(load.get("p99_max_seconds") or 0)
    load_reason = load.get("reason")
    load_passed = completed == requests and load.get("failure_lines") == 0 and p95 <= p95_max and p99 <= p99_max
    add(
        "live_load",
        load_passed,
        f"{load_path}: completed={completed}/{requests} failures={load.get('failure_lines')} p95={p95}/{p95_max} p99={p99}/{p99_max}{'; reason=' + load_reason if (not load_passed and load_reason) else ''}",
        "Read-only live load must complete all requests with no failures and within p95/p99 latency gates.",
    )
else:
    add("live_load", False, f"missing {load_path}", "Live load JSON summary is required.")

signoff_path = os.environ["LIVE_SIGNOFF_LOG"]
signoff_text = read_text(signoff_path)
signoff_passed = bool(signoff_text and "summary: mode=live failures=0" in signoff_text)
signoff_reason = skip_reason_from_text(signoff_text)
signoff_digest = source_digest_from_text(signoff_text)
signoff_digest_ok = signoff_digest == current_digest
add(
    "live_production_signoff",
    signoff_passed and signoff_digest_ok,
    f"{signoff_path}: {'summary: mode=live failures=0' if signoff_passed else 'missing passing summary'} source_digest={signoff_digest or '<missing>'} current_source_digest={current_digest} digest_match={signoff_digest_ok}{'; reason=' + signoff_reason if (not signoff_passed and signoff_reason) else ''}",
    "Live production signoff wrapper must pass with failures=0 and match the current source digest.",
)

passed = sum(1 for check in checks if check["passed"])
failed = len(checks) - passed
summary = {
    "generated_at": datetime.now(timezone.utc).replace(microsecond=0).isoformat(),
    "status": "pass" if failed == 0 else "fail",
    "passed": passed,
    "failed": failed,
    "current_source_digest": current_digest,
    "release_candidate_json": rc_path,
    "release_candidate": {
        "image": (rc or {}).get("image"),
        "image_id": (rc or {}).get("image_id"),
        "tag": rc_tag,
        "source_digest": (rc or {}).get("source_digest"),
        "matches_current_source": bool(rc and (rc or {}).get("source_digest") == current_digest),
        "container_smoke": (rc or {}).get("container_smoke"),
    },
    "expected_published_image": expected_image,
    "expected_published_tag": expected_tag,
    "expected_image_platform": expected_image_platform,
    "target_image": target_image,
    "target_tag": expected_tag,
    "evidence_paths": {
        "registry_image_json": reg_path,
        "platform_readiness_log": platform_path,
        "platform_smoke_log": smoke_path,
        "live_regression_log": live_reg_path,
        "live_load_json": load_path,
        "live_signoff_log": signoff_path,
        "local_signoff_log": local_path,
        "upstream_wai_log": wai_path,
        "security_scan_json": security_path,
    },
    "checks": checks,
}
Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")

lines = [
    "# shared-rest Production Completion Audit",
    "",
    f"- Status: `{summary['status']}`",
    f"- Passed: `{passed}`",
    f"- Failed: `{failed}`",
    f"- Current source digest: `{current_digest}`",
    f"- Target image: `{target_image or '<missing>'}`",
    f"- Target tag: `{expected_tag or '<missing>'}`",
    "",
    "## Checks",
    "",
]
for check in checks:
    state = "PASS" if check["passed"] else "FAIL"
    lines.extend([
        f"### {state} {check['name']}",
        "",
        f"- Requirement: {check['requirement']}",
        f"- Evidence: `{check['evidence']}`",
        "",
    ])
Path(os.environ["REPORT"]).write_text("\n".join(lines))

print(f"production completion audit: status={summary['status']} passed={passed} failed={failed} output={os.environ['OUTPUT']} report={os.environ['REPORT']}")
if failed:
    raise SystemExit(1)
PY
