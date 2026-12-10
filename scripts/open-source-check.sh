#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RUN_TESTS="${RUN_TESTS:-true}"
RUN_RACE="${RUN_RACE:-true}"
RUN_TRIVY="${RUN_TRIVY:-false}"
REQUIRE_LICENSE="${REQUIRE_LICENSE:-false}"

failures=0
warnings=0

pass() {
  printf 'PASS %s\n' "$1"
}

warn() {
  warnings=$((warnings + 1))
  printf 'WARN %s\n' "$1"
}

fail() {
  failures=$((failures + 1))
  printf 'FAIL %s\n' "$1" >&2
}

run() {
  local name="$1"
  shift
  if "$@"; then
    pass "${name}"
  else
    fail "${name}"
  fi
}

cd "${ROOT}"

required=(
  README.md
  CONTRIBUTING.md
  SECURITY.md
  CHANGELOG.md
  .gitignore
  .dockerignore
  .env.example
  go.mod
  go.sum
)
for path in "${required[@]}"; do
  if [[ ! -s "${path}" ]]; then
    fail "required file is missing or empty: ${path}"
  fi
done

if [[ -s LICENSE ]]; then
  pass "license file is present"
elif [[ "${REQUIRE_LICENSE}" == "true" ]]; then
  fail "LICENSE is required for public release"
else
  warn "LICENSE is not selected; set REQUIRE_LICENSE=true for the public-release gate"
fi

generated="$({
  find . \
    -path './.git' -prune -o \
    -path './bin' -prune -o \
    -path './tmp' -prune -o \
    -type f \( -name '*.pyc' -o -name '*.pyo' -o -name '.DS_Store' -o -name '*.swp' \) -print
} | sed '/^$/d')"
if [[ -n "${generated}" ]]; then
  printf '%s\n' "${generated}" >&2
  fail "generated/cache files exist in the source tree"
else
  pass "no generated/cache files outside ignored build directories"
fi

sensitive_patterns='(/home/[^ /]+|[0-9]{12}\.dkr\.ecr\.|arn:aws:(iam|eks|sts):[^[:space:]]*[0-9]{12}|([a-z0-9-]+\.)*verdent\.ai|-----BEGIN ([A-Z0-9 ]+ )?PRIVATE KEY-----|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16})'
if rg -n -i --hidden \
  -g '!tmp/**' \
  -g '!bin/**' \
  -g '!scripts/open-source-check.sh' \
  "${sensitive_patterns}" .; then
  fail "private infrastructure, credential, or host-specific patterns found"
else
  pass "no private infrastructure or host-specific patterns"
fi

if rg -n --hidden -g '!tmp/**' -g '!bin/**' -g '!scripts/open-source-check.sh' \
  '(^|[^A-Za-z])(replace-me|example-secret|example-password)([^A-Za-z]|$)' \
  --glob '!.env.example' . >/dev/null; then
  fail "placeholder secrets are present outside .env.example"
else
  pass "secret placeholders are confined to .env.example"
fi

if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  pass "Git worktree detected"
else
  warn "Git metadata is absent; public-history safety cannot be audited yet"
fi

run "shell syntax" bash -c 'for file in scripts/*.sh; do bash -n "$file"; done'

unformatted="$(gofmt -l cmd internal scripts/tools)"
if [[ -n "${unformatted}" ]]; then
  printf '%s\n' "${unformatted}" >&2
  fail "Go files need gofmt"
else
  pass "gofmt"
fi

run "module integrity" go mod verify
if [[ "${RUN_TESTS}" == "true" ]]; then
  run "go test" go test ./...
  run "go vet" go vet ./...
fi
if [[ "${RUN_RACE}" == "true" ]]; then
  run "go test -race" go test -race ./...
fi

if [[ "${RUN_TRIVY}" == "true" ]]; then
  if command -v trivy >/dev/null 2>&1; then
    run "Trivy filesystem scan" trivy fs \
      --scanners vuln,secret \
      --severity HIGH,CRITICAL \
      --exit-code 1 \
      --skip-dirs tmp \
      --skip-dirs bin \
      .
  else
    fail "RUN_TRIVY=true but trivy is unavailable"
  fi
fi

printf 'open-source check: failures=%d warnings=%d\n' "${failures}" "${warnings}"
if ((failures > 0)); then
  exit 1
fi
