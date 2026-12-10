#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE_URL="${BASE_URL:-}"
URL="${URL:-}"
PATH_QUERY="${PATH_QUERY:-/projects?select=id,name,tasks(id,title,metadata-%3E%3Estatus)&tasks.order=id.asc&order=id.asc}"
AUTH_HEADER="${AUTH_HEADER:-}"
AUTH_BEARER="${AUTH_BEARER:-}"
APIKEY="${APIKEY:-}"
REQUESTS="${REQUESTS:-1200}"
CONCURRENCY="${CONCURRENCY:-48}"
TIMEOUT="${TIMEOUT:-10}"
P95_MAX_SECONDS="${P95_MAX_SECONDS:-2.0}"
P99_MAX_SECONDS="${P99_MAX_SECONDS:-5.0}"
LOAD_SUMMARY="${LOAD_SUMMARY:-${ROOT}/tmp/live-load-summary.json}"
ALLOWED_STATUS="${ALLOWED_STATUS:-200 206}"

if [[ -z "${URL}" ]]; then
  if [[ -z "${BASE_URL}" ]]; then
    cat >&2 <<'EOF'
usage:
  BASE_URL=https://host/p/<project-ref>/rest/v1 \
  AUTH_BEARER=<jwt> \
  scripts/live-load.sh

Optional:
  URL             Full URL to load test. Overrides BASE_URL + PATH_QUERY.
  PATH_QUERY      Read-only REST path/query appended to BASE_URL.
  AUTH_HEADER     Full auth header, for example "Authorization: Bearer ...".
  AUTH_BEARER     Bearer token used when AUTH_HEADER is not set.
  APIKEY          Optional Supabase apikey header.
  REQUESTS        Total requests. Default: 1200.
  CONCURRENCY     Concurrent workers. Default: 48.
  P95_MAX_SECONDS p95 latency gate. Default: 2.0.
  P99_MAX_SECONDS p99 latency gate. Default: 5.0.
  LOAD_SUMMARY    JSON summary path. Default: tmp/live-load-summary.json.

The script is read-only and only sends GET requests.
EOF
    exit 2
  fi
  URL="${BASE_URL%/}${PATH_QUERY}"
fi

mkdir -p "$(dirname "${LOAD_SUMMARY}")"
workdir="$(mktemp -d)"
cleanup() {
  rm -rf "${workdir}"
}
trap cleanup EXIT

curl_headers=()
if [[ -n "${AUTH_HEADER}" ]]; then
  curl_headers+=(-H "${AUTH_HEADER}")
elif [[ -n "${AUTH_BEARER}" ]]; then
  curl_headers+=(-H "Authorization: Bearer ${AUTH_BEARER}")
fi
if [[ -n "${APIKEY}" ]]; then
  curl_headers+=(-H "apikey: ${APIKEY}")
fi

timings="${workdir}/timings.txt"
statuses="${workdir}/statuses.txt"
failures="${workdir}/failures.txt"
: >"${timings}"
: >"${statuses}"
: >"${failures}"

start_ns="$(date +%s%N)"
running=0
for i in $(seq 1 "${REQUESTS}"); do
  (
    line="$(curl -sS --max-time "${TIMEOUT}" -o /dev/null -w '%{http_code} %{time_total}\n' "${curl_headers[@]}" "${URL}" 2>>"${failures}")" || {
      echo "request ${i} curl failed" >>"${failures}"
      exit 0
    }
    status="${line%% *}"
    timing="${line#* }"
    echo "${status}" >>"${statuses}"
    echo "${timing}" >>"${timings}"
    case " ${ALLOWED_STATUS} " in
      *" ${status} "*) ;;
      *) echo "request ${i} unexpected status ${status}" >>"${failures}" ;;
    esac
  ) &
  running=$((running + 1))
  if [[ "${running}" -ge "${CONCURRENCY}" ]]; then
    wait -n
    running=$((running - 1))
  fi
done
while [[ "${running}" -gt 0 ]]; do
  wait -n
  running=$((running - 1))
done
end_ns="$(date +%s%N)"

python3 - <<PY
import json
from collections import Counter
from pathlib import Path

req = int(${REQUESTS@Q})
p95_max = float(${P95_MAX_SECONDS@Q})
p99_max = float(${P99_MAX_SECONDS@Q})
elapsed = (int(${end_ns@Q}) - int(${start_ns@Q})) / 1_000_000_000
timings_path = Path(${timings@Q})
statuses_path = Path(${statuses@Q})
failures_path = Path(${failures@Q})
times = sorted(float(x) for x in timings_path.read_text().splitlines() if x.strip())
statuses = [x.strip() for x in statuses_path.read_text().splitlines() if x.strip()]
failures = failures_path.read_text()

def percentile(values, pct):
    if not values:
        return 0.0
    idx = max(0, min(len(values) - 1, int(len(values) * pct) - 1))
    return values[idx]

p50 = percentile(times, 0.50)
p95 = percentile(times, 0.95)
p99 = percentile(times, 0.99)
max_latency = times[-1] if times else 0.0
rps = len(times) / elapsed if elapsed > 0 else 0.0
summary = {
    "url": ${URL@Q},
    "requests": req,
    "completed": len(times),
    "concurrency": int(${CONCURRENCY@Q}),
    "rps": round(rps, 1),
    "p50_seconds": round(p50, 3),
    "p95_seconds": round(p95, 3),
    "p99_seconds": round(p99, 3),
    "max_seconds": round(max_latency, 3),
    "elapsed_seconds": round(elapsed, 2),
    "p95_max_seconds": p95_max,
    "p99_max_seconds": p99_max,
    "status_counts": dict(sorted(Counter(statuses).items())),
    "failure_lines": len([line for line in failures.splitlines() if line.strip()]),
}
Path(${LOAD_SUMMARY@Q}).write_text(json.dumps(summary, sort_keys=True) + "\n")

errors = []
if len(times) != req:
    errors.append(f"expected {req} completed timings, got {len(times)}")
if failures.strip():
    errors.append(f"failures were recorded:\n{failures}")
if p95 > p95_max:
    errors.append(f"p95 {p95:.3f}s exceeds {p95_max:.3f}s")
if p99 > p99_max:
    errors.append(f"p99 {p99:.3f}s exceeds {p99_max:.3f}s")
if errors:
    raise SystemExit("\n".join(errors))
print(
    f"live load passed: requests={req} concurrency={${CONCURRENCY@Q}} "
    f"rps={rps:.1f} p50={p50:.3f}s p95={p95:.3f}s "
    f"p99={p99:.3f}s max={max_latency:.3f}s elapsed={elapsed:.2f}s"
)
PY
