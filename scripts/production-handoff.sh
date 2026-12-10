#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON:-}"
PUBLISH_PLAN_JSON="${PUBLISH_PLAN_JSON:-${ROOT}/tmp/publish-candidate-plan.json}"
ROLLOUT_PLAN_JSON="${ROLLOUT_PLAN_JSON:-${ROOT}/tmp/production-rollout-plan.json}"
PRODUCTION_EVIDENCE_JSON="${PRODUCTION_EVIDENCE_JSON:-${ROOT}/tmp/production-evidence-collect.json}"
AUDIT_JSON="${AUDIT_JSON:-${ROOT}/tmp/production-completion-audit.json}"
OUTPUT="${OUTPUT:-${ROOT}/tmp/production-handoff.json}"
REPORT="${REPORT:-${ROOT}/tmp/production-handoff.md}"

mkdir -p "$(dirname "${OUTPUT}")" "$(dirname "${REPORT}")"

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
  exit 2
fi

RELEASE_CANDIDATE_JSON="${RELEASE_CANDIDATE_JSON}" \
PUBLISH_PLAN_JSON="${PUBLISH_PLAN_JSON}" \
ROLLOUT_PLAN_JSON="${ROLLOUT_PLAN_JSON}" \
PRODUCTION_EVIDENCE_JSON="${PRODUCTION_EVIDENCE_JSON}" \
AUDIT_JSON="${AUDIT_JSON}" \
OUTPUT="${OUTPUT}" \
REPORT="${REPORT}" \
python3 - <<'PY'
import hashlib
import json
import os
import re
from datetime import datetime, timezone
from pathlib import Path


root = Path.cwd()


def read_json(path):
    p = Path(path)
    if not path or not p.exists():
        return None
    return json.loads(p.read_text())


def source_digest():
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


def abs_path(path):
    p = Path(path)
    if not p.is_absolute():
        p = root / p
    return p


def path_record(path):
    p = abs_path(path)
    record = {
        "path": str(path),
        "abs_path": str(p),
        "exists": p.exists(),
    }
    if p.exists() and p.is_file():
        data = p.read_bytes()
        record["sha256"] = hashlib.sha256(data).hexdigest()
        record["bytes"] = len(data)
    return record


def add_file(files, path):
    if not path:
        return
    key = str(path)
    if key not in files:
        files[key] = path_record(path)


def evidence_path_from_text(text):
    if not text:
        return None
    match = re.match(r"([^:]+):", text)
    if not match:
        return None
    path = match.group(1)
    if path.startswith("/"):
        return path
    if path.startswith("tmp/"):
        return path
    return None


rc_path = os.environ["RELEASE_CANDIDATE_JSON"]
publish_plan_path = os.environ["PUBLISH_PLAN_JSON"]
rollout_plan_path = os.environ["ROLLOUT_PLAN_JSON"]
evidence_path = os.environ["PRODUCTION_EVIDENCE_JSON"]
audit_path = os.environ["AUDIT_JSON"]

rc = read_json(rc_path)
publish_plan = read_json(publish_plan_path) or {}
rollout_plan = read_json(rollout_plan_path) or {}
evidence = read_json(evidence_path) or {}
audit = read_json(audit_path) or {}

current_digest = source_digest()
rc_digest = (rc or {}).get("source_digest", "")
rc_current = bool(rc and rc_digest == current_digest)

checks = audit.get("checks") or []
check_by_name = {check.get("name"): check for check in checks}
local_gate_names = ["release_candidate", "full_upstream_wai", "security_vulnerability_scan", "local_production_signoff"]
local_gates_passed = all(check_by_name.get(name, {}).get("passed") is True for name in local_gate_names)
audit_status = audit.get("status", "missing")
if audit_status == "pass":
    status = "production_complete"
elif rc_current and local_gates_passed:
    status = "awaiting_external_gates"
elif not rc_current:
    status = "stale_release_candidate"
else:
    status = "local_gates_incomplete"

target_image = (
    evidence.get("target_image")
    or rollout_plan.get("target_image")
    or publish_plan.get("target_image")
    or ""
)

external_failures = [
    {
        "name": check.get("name"),
        "requirement": check.get("requirement"),
        "evidence": check.get("evidence"),
    }
    for check in checks
    if not check.get("passed") and check.get("name") not in local_gate_names
]

commands = rollout_plan.get("commands") or []
write_commands = [item for item in commands if item.get("mutates_external_state")]
read_only_commands = [item for item in commands if not item.get("mutates_external_state")]

commands_by_phase = {}
for item in commands:
    commands_by_phase.setdefault(item.get("phase"), []).append(item)

missing_inputs = evidence.get("missing_inputs") or {}


def command_texts(phases):
    out = []
    for phase in phases:
        out.extend(item.get("command") for item in commands_by_phase.get(phase, []) if item.get("command"))
    return out


def missing_for_check(name):
    if name in {"platform_readiness_strict", "platform_shared_rest_smoke"}:
        return missing_inputs.get("platform") or []
    if name == "live_data_plane_regression":
        return missing_inputs.get("live_regression") or missing_inputs.get("live") or []
    if name == "live_load":
        return missing_inputs.get("live_load") or missing_inputs.get("live") or []
    if name == "live_production_signoff":
        return missing_inputs.get("production_signoff") or []
    return []


next_actions = {
    "release_candidate": "Rebuild the local release candidate from current source and rerun container smoke.",
    "full_upstream_wai": "Rerun make upstream-wai-conformance-full-local on current source.",
    "security_vulnerability_scan": "Rerun the HIGH/CRITICAL image vulnerability scan for the current release candidate.",
    "local_production_signoff": "Rerun make production-signoff-local on current source.",
    "registry_published_image": "Publish the target image, then rerun the registry image check.",
    "platform_readiness_strict": "Roll out the target image to every shared-rest shard, wait for rollout, then rerun strict platform readiness.",
    "platform_shared_rest_smoke": "After rollout, rerun the shared-rest pod endpoint smoke against the target image.",
    "live_data_plane_regression": "Provide the post-rollout project REST BASE_URL and auth, then rerun live regression.",
    "live_load": "Provide the post-rollout project REST BASE_URL or full URL and auth, then rerun live load.",
    "live_production_signoff": "Provide live endpoint/auth and expected image inputs, then rerun the live production signoff wrapper.",
}

command_phases = {
    "registry_published_image": ["publish", "verify_registry"],
    "platform_readiness_strict": ["rollout", "rollout_wait", "platform_readiness"],
    "platform_shared_rest_smoke": ["platform_pod_smoke"],
    "live_data_plane_regression": ["live_regression"],
    "live_load": ["live_load"],
    "live_production_signoff": ["live_production_signoff"],
}

completion_checklist = []
for check in checks:
    name = check.get("name")
    passed = check.get("passed") is True
    category = "local" if name in local_gate_names else "external"
    missing_for_gate = missing_for_check(name)
    if passed:
        state = "passed"
    elif missing_for_gate:
        state = "missing_input"
    elif category == "local":
        state = "failed_local_gate"
    else:
        state = "awaiting_external_gate"
    completion_checklist.append({
        "name": name,
        "state": state,
        "category": category,
        "passed": passed,
        "requirement": check.get("requirement"),
        "evidence": check.get("evidence"),
        "missing_inputs": missing_for_gate,
        "next_action": next_actions.get(name, "Rerun the corresponding gate and inspect the evidence."),
        "commands": command_texts(command_phases.get(name, [])),
    })

files = {}
add_file(files, rc_path)
for suffix in (".md", ".docker-build.log", ".container-smoke.log"):
    tag = (rc or {}).get("tag")
    if tag:
        add_file(files, root / "tmp" / f"release-candidate-{tag}{suffix}")
for path in [
    publish_plan_path,
    str(Path(publish_plan_path).with_suffix(".md")),
    rollout_plan_path,
    str(Path(rollout_plan_path).with_suffix(".md")),
    evidence_path,
    str(Path(evidence_path).with_suffix(".txt")),
    audit_path,
    str(Path(audit_path).with_suffix(".md")),
]:
    add_file(files, path)
for step in evidence.get("steps") or []:
    add_file(files, step.get("evidence"))
for value in (rollout_plan.get("evidence_outputs") or {}).values():
    add_file(files, value)
for check in checks:
    add_file(files, evidence_path_from_text(check.get("evidence", "")))
for extra in [
    "tmp/upstream-wai-full.latest.log",
    "tmp/production-signoff-local.txt",
]:
    add_file(files, extra)

summary = {
    "generated_at": datetime.now(timezone.utc).replace(microsecond=0).isoformat(),
    "status": status,
    "target_image": target_image,
    "release_candidate": {
        "json": rc_path,
        "image": (rc or {}).get("image"),
        "image_id": (rc or {}).get("image_id"),
        "tag": (rc or {}).get("tag"),
        "platform": (rc or {}).get("platform") or f"{(rc or {}).get('os', '')}/{(rc or {}).get('architecture', '')}",
        "expected_platform": audit.get("expected_image_platform") or evidence.get("expected_image_platform") or "",
        "source_digest": rc_digest,
        "current_source_digest": current_digest,
        "matches_current_source": rc_current,
        "container_smoke": (rc or {}).get("container_smoke"),
    },
    "audit": {
        "json": audit_path,
        "status": audit_status,
        "passed": audit.get("passed"),
        "failed": audit.get("failed"),
        "local_gates_passed": local_gates_passed,
        "external_failures": external_failures,
    },
    "missing_inputs": evidence.get("missing_inputs") or {},
    "completion_checklist": completion_checklist,
    "external_write_commands": write_commands,
    "read_only_commands": read_only_commands,
    "evidence_files": sorted(files.values(), key=lambda item: item["path"]),
}

Path(os.environ["OUTPUT"]).write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")

lines = [
    "# shared-rest Production Handoff",
    "",
    f"- Status: `{status}`",
    f"- Target image: `{target_image or '<missing>'}`",
    f"- Release candidate: `{summary['release_candidate']['image']}`",
    f"- Image ID: `{summary['release_candidate']['image_id']}`",
    f"- Platform: `{summary['release_candidate']['platform']}`",
    f"- Expected platform: `{summary['release_candidate']['expected_platform'] or '<not set>'}`",
    f"- Source digest: `{summary['release_candidate']['source_digest']}`",
    f"- Current source digest: `{summary['release_candidate']['current_source_digest']}`",
    f"- Matches current source: `{str(rc_current).lower()}`",
    f"- Audit status: `{audit_status}`",
    f"- Audit passed/failed: `{audit.get('passed')}` / `{audit.get('failed')}`",
    "",
    "## Missing Inputs",
    "",
]
missing = summary["missing_inputs"]
if missing:
    for group, values in missing.items():
        rendered = ", ".join(values) if values else "<none>"
        lines.append(f"- `{group}`: {rendered}")
else:
    lines.append("- `<none>`")

lines.extend(["", "## Completion Checklist", ""])
if completion_checklist:
    for item in completion_checklist:
        marker = "x" if item["passed"] else " "
        lines.append(f"- [{marker}] `{item['name']}` `{item['state']}`: {item['next_action']}")
        if item.get("missing_inputs"):
            lines.append(f"  - Missing inputs: `{', '.join(item['missing_inputs'])}`")
        if item.get("commands"):
            lines.append(f"  - Commands: `{'; '.join(item['commands'])}`")
        lines.append(f"  - Evidence: `{item.get('evidence')}`")
else:
    lines.append("- `<none>`")

lines.extend(["", "## External Failures", ""])
if external_failures:
    for item in external_failures:
        lines.append(f"- `{item['name']}`: {item['evidence']}")
else:
    lines.append("- `<none>`")

lines.extend(["", "## External Write Commands", ""])
if write_commands:
    for item in write_commands:
        phase = item.get("phase", "write")
        namespace = f" `{item['namespace']}`" if item.get("namespace") else ""
        lines.append(f"- `{phase}`{namespace}: `{item.get('command')}`")
else:
    lines.append("- `<none>`")

lines.extend(["", "## Read-Only Commands", ""])
if read_only_commands:
    for item in read_only_commands:
        phase = item.get("phase", "read-only")
        namespace = f" `{item['namespace']}`" if item.get("namespace") else ""
        lines.append(f"- `{phase}`{namespace}: `{item.get('command')}`")
else:
    lines.append("- `<none>`")

lines.extend(["", "## Evidence Files", ""])
for item in summary["evidence_files"]:
    if item.get("exists"):
        lines.append(f"- `{item['path']}` sha256 `{item.get('sha256')}` bytes `{item.get('bytes')}`")
    else:
        lines.append(f"- `{item['path']}` missing")

lines.append("")
Path(os.environ["REPORT"]).write_text("\n".join(lines))

print(f"production handoff written: output={os.environ['OUTPUT']} report={os.environ['REPORT']} status={status}")
if status in {"stale_release_candidate", "local_gates_incomplete"}:
    raise SystemExit(1)
PY
