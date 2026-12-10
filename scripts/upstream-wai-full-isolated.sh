#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LOG_DIR="${UPSTREAM_WAI_ISOLATED_LOG_DIR:-${ROOT}/tmp/upstream-wai-isolated}"
STOP_ON_FAIL=false
ONLY_REGEX=""
START_AT=""

usage() {
  cat <<'EOF'
usage:
  scripts/upstream-wai-full-isolated.sh [--only REGEX] [--start-at GROUP] [--stop-on-fail] [GROUP ...]

Runs the upstream PostgREST WAI conformance suite one group at a time. Each group
gets a fresh local fixture database and fresh shared-rest profile processes by
delegating to scripts/upstream-wai-full-local.sh with hspec --match.

This is slower than scripts/upstream-wai-full-local.sh, but it avoids false
failures from upstream specs that intentionally commit fixture mutations.

Options:
  --only REGEX      Run only groups whose label matches REGEX.
  --start-at GROUP  Skip groups until GROUP is reached.
  --stop-on-fail    Stop at the first failing group.

Environment:
  UPSTREAM_WAI_ISOLATED_LOG_DIR  Log directory. Default: tmp/upstream-wai-isolated
  Any environment accepted by scripts/upstream-wai-full-local.sh is forwarded.
EOF
}

groups=(
  "Feature.Auth.AudienceJwtSecretSpec.disabledSpec"
  "Feature.Auth.AuthSpec"
  "Feature.ConcurrentSpec"
  "Feature.CorsSpec"
  "Feature.CustomMediaSpec"
  "Feature.NoSuperuserSpec"
  "Feature.OpenApi.OpenApiSpec"
  "Feature.OptionsSpec"
  "Feature.Query.AndOrParamsSpec"
  "Feature.Query.ComputedRelsSpec"
  "Feature.Query.DeleteSpec"
  "Feature.Query.EmbedDisambiguationSpec"
  "Feature.Query.EmbedInnerJoinSpec"
  "Feature.Query.InsertSpec"
  "Feature.Query.JsonOperatorSpec"
  "Feature.Query.NullsStripSpec"
  "Feature.Query.PgErrorCodeMappingSpec"
  "Feature.Query.PgSafeUpdateSpec.disabledSpec"
  "Feature.Query.PlanSpec.disabledSpec"
  "Feature.Query.Preferences.HandlingSpec"
  "Feature.Query.Preferences.MaxAffectedSpec"
  "Feature.Query.QuerySpec"
  "Feature.Query.RawOutputTypesSpec"
  "Feature.Query.RelatedQueriesSpec"
  "Feature.Query.RpcSpec"
  "Feature.Query.SingularSpec"
  "Feature.Query.SpreadQueriesSpec"
  "Feature.Query.UpdateSpec"
  "Feature.Query.UpsertSpec"
  "Feature.Query.RangeSpec"
  "Feature.Query.QueryLimitedSpec"
  "Feature.Query.UnicodeSpec"
  "Feature.DisabledOpenApiSpec"
  "Feature.OpenApi.IgnorePrivOpenApiSpec"
  "Feature.OpenApi.ProxySpec"
  "Feature.OpenApi.SecurityOpenApiSpec"
  "Feature.Auth.NoAnonSpec"
  "Feature.Auth.NoJwtSecretSpec"
  "Feature.Auth.BinaryJwtSecretSpec"
  "Feature.Auth.AudienceJwtSecretSpec"
  "Feature.Auth.AsymmetricJwtSpec.jwk"
  "Feature.Auth.AsymmetricJwtSpec.jwkSet"
  "Feature.ExtraSearchPathSpec"
  "Feature.Query.PostGISSpec"
  "Feature.OpenApi.RootSpec"
  "Feature.RpcPreRequestGucsSpec"
  "Feature.Query.MultipleSchemaSpec"
  "Feature.Query.PlanSpec"
  "Feature.ObservabilitySpec"
  "Feature.Query.ServerTimingSpec"
  "Feature.Query.AggregateFunctionsSpec.allowed"
  "Feature.Query.AggregateFunctionsSpec.disallowed"
  "Feature.Query.Preferences.TimezoneSpec.enabledSpec"
  "Feature.Query.Preferences.TimezoneSpec.disabledSpec"
  "Feature.RollbackSpec.allowed"
  "Feature.RollbackSpec.disallowed"
  "Feature.RollbackSpec.forced"
  "Feature.Query.PgSafeUpdateSpec"
)

positional=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --only)
      ONLY_REGEX="${2:-}"
      shift 2
      ;;
    --only=*)
      ONLY_REGEX="${1#*=}"
      shift
      ;;
    --start-at)
      START_AT="${2:-}"
      shift 2
      ;;
    --start-at=*)
      START_AT="${1#*=}"
      shift
      ;;
    --stop-on-fail)
      STOP_ON_FAIL=true
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      positional+=("$@")
      break
      ;;
    *)
      positional+=("$1")
      shift
      ;;
  esac
done

if [[ ${#positional[@]} -gt 0 ]]; then
  groups=("${positional[@]}")
fi

mkdir -p "${LOG_DIR}"
summary="${LOG_DIR}/summary.tsv"
: > "${summary}"

safe_name() {
  local value="$1"
  value="${value//[^A-Za-z0-9_.-]/_}"
  printf '%s' "${value}"
}

started=false
if [[ -z "${START_AT}" ]]; then
  started=true
fi

passed=0
failed=0
skipped=0
failures=()

for group in "${groups[@]}"; do
  if [[ "${started}" != "true" ]]; then
    if [[ "${group}" == "${START_AT}" ]]; then
      started=true
    else
      skipped=$((skipped + 1))
      continue
    fi
  fi

  if [[ -n "${ONLY_REGEX}" ]] && ! [[ "${group}" =~ ${ONLY_REGEX} ]]; then
    skipped=$((skipped + 1))
    continue
  fi

  log="${LOG_DIR}/$(safe_name "${group}").log"
  printf '==> %s\n' "${group}"
  start_ts="$(date +%s)"
  if UPSTREAM_WAI_KEEP_WORKDIR=true \
     UPSTREAM_WAI_FULL_LOG="${log}" \
     "${ROOT}/scripts/upstream-wai-full-local.sh" -- -- --match "${group}"; then
    status=PASS
    passed=$((passed + 1))
  else
    status=FAIL
    failed=$((failed + 1))
    failures+=("${group}")
  fi
  elapsed=$(( $(date +%s) - start_ts ))
  printf '%s\t%s\t%ss\t%s\n' "${status}" "${group}" "${elapsed}" "${log}" | tee -a "${summary}"
  if [[ "${status}" == "FAIL" && "${STOP_ON_FAIL}" == "true" ]]; then
    break
  fi
done

printf '\nSummary: passed=%s failed=%s skipped=%s logs=%s\n' "${passed}" "${failed}" "${skipped}" "${LOG_DIR}"
if [[ ${#failures[@]} -gt 0 ]]; then
  printf 'Failing groups:\n'
  printf '  %s\n' "${failures[@]}"
  exit 1
fi
