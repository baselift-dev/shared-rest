#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
POSTGREST_SOURCE_DIR="${POSTGREST_SOURCE_DIR:-${ROOT}/../postgrest}"
REPORT="${REPORT:-${ROOT}/tmp/upstream-conformance-audit.md}"
FAIL_ON_GAP="${FAIL_ON_GAP:-false}"

if [[ ! -d "${POSTGREST_SOURCE_DIR}/test/spec/Feature" ]]; then
  echo "missing PostgREST spec directory: ${POSTGREST_SOURCE_DIR}/test/spec/Feature" >&2
  exit 1
fi

mkdir -p "$(dirname "${REPORT}")"

POSTGREST_SOURCE_DIR="${POSTGREST_SOURCE_DIR}" REPORT="${REPORT}" FAIL_ON_GAP="${FAIL_ON_GAP}" python3 - <<'PY'
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path
import os
import sys

source = Path(os.environ["POSTGREST_SOURCE_DIR"])
report = Path(os.environ["REPORT"])
fail_on_gap = os.environ.get("FAIL_ON_GAP", "false").lower() in ("1", "true", "yes")

feature_root = source / "test/spec/Feature"
specs = sorted(str(path.relative_to(feature_root)) for path in feature_root.rglob("*Spec.hs"))

# Status values:
# - covered: exercised by local unit/e2e plus native/upstream-fixture harnesses for the named feature area.
# - partial: representative behavior is covered, but not the full upstream Haskell/WAI spec file.
# - gap: known missing or weakly covered area that must be implemented or explicitly waived before full upstream conformance.
# - not_applicable: upstream PostgREST process behavior that is outside shared-rest's product surface.
coverage = {
    "Auth/AsymmetricJwtSpec.hs": ("covered", "Official RS256 asymmetric single-JWK token access is unit and upstream-fixture covered."),
    "Auth/AudienceJwtSecretSpec.hs": ("covered", "JWT audience and PostgREST-style aliases are unit-covered."),
    "Auth/AuthSpec.hs": ("covered", "Privilege checks, JWT DB functions, request.jwt.claims GUC reads, empty/expired/invalid registered claims, pre-request role switching, and Bearer/bearer schemes are upstream-fixture or source-expectation covered."),
    "Auth/BinaryJwtSecretSpec.hs": ("covered", "Base64 project secret handling is unit-covered."),
    "Auth/NoAnonSpec.hs": ("covered", "No-anon startup behavior is upstream-fixture covered for authenticated access and unauthenticated PGRST302/WWW-Authenticate responses."),
    "Auth/NoJwtSecretSpec.hs": ("covered", "Missing/invalid JWT secret paths are unit and smoke covered."),
    "ConcurrentSpec.hs": ("covered", "The upstream race case is fixture-covered with 10 concurrent /fakefake requests returning stable PGRST205 responses."),
    "CorsSpec.hs": ("covered", "Preflight request headers, exposed headers, wildcard OPTIONS without Origin, and GeoJSON OPTIONS are unit and upstream-fixture covered."),
    "ExtraSearchPathSpec.hs": ("covered", "DB_EXTRA_SEARCH_PATH/PGRST_DB_EXTRA_SEARCH_PATH behavior is unit/e2e covered."),
    "NoSuperuserSpec.hs": ("covered", "The upstream /rpc/is_superuser assertion is fixture-covered against native PostgREST and shared-rest."),
    "ObservabilitySpec.hs": ("covered", "Health/readiness/live/metrics are smoke-covered and upstream X-Request-Id trace headers are fixture-covered for root, relation, and RPC HEAD requests."),
    "OpenApi/DisabledOpenApiSpec.hs": ("covered", "OPENAPI_MODE=disabled and PGRST126 are smoke/container-smoke covered."),
    "OpenApi/IgnorePrivOpenApiSpec.hs": ("covered", "follow-privileges/ignore-privileges OpenAPI modes are unit/e2e covered."),
    "OpenApi/OpenApiSpec.hs": ("covered", "Native v12 OpenAPI semantics plus strict official-fixture bytes are gated."),
    "OpenApi/ProxySpec.hs": ("covered", "OPENAPI_SERVER_PROXY_URI host/scheme/basePath behavior is unit and strict fixture covered."),
    "OpenApi/RootSpec.hs": ("covered", "DB_ROOT_SPEC root routine output is e2e covered."),
    "OpenApi/SecurityOpenApiSpec.hs": ("covered", "OpenAPI JWT security definition output is unit-covered."),
    "OptionsSpec.hs": ("covered", "OPTIONS Allow behavior for relation/root/RPC/unknown resources is e2e and fixture covered."),
    "Query/AggregateFunctionsSpec.hs": ("covered", "Aggregate select and aggregate-disabled PGRST123 are e2e/smoke covered."),
    "Query/AndOrParamsSpec.hs": ("covered", "Nested boolean logic is unit/e2e covered and upstream fixture includes boolean OR."),
    "Query/ComputedRelsSpec.hs": ("covered", "Computed relationships including ROWS 1 to-one semantics are unit/e2e/fixture covered."),
    "Query/CustomMediaSpec.hs": ("covered", "Custom media handlers for relations, RPC, and mutation representations are e2e covered."),
    "Query/DeleteSpec.hs": ("covered", "DELETE behavior and mutation representations are e2e covered."),
    "Query/EmbedDisambiguationSpec.hs": ("covered", "The official ambiguity matrix for FK names, columns, recursive self-embeds, view-derived FKs, internal exposed junction views, hidden junction errors, and homonym errors is upstream-fixture covered against native PostgREST."),
    "Query/EmbedInnerJoinSpec.hs": ("covered", "!inner and null-embed filters are unit/e2e/fixture covered."),
    "Query/ErrorSpec.hs": ("covered", "Core PGRST and SQLSTATE envelopes, Proxy-Status, table-similarity PGRST205 hints, custom PT/PGRST SQLSTATE errors, stack-depth/cardinality errors, and malformed JWT PGRST301 behavior are fixture-covered."),
    "Query/InsertSpec.hs": ("covered", "POST insert/upsert/defaults/payload errors are e2e and fixture covered."),
    "Query/JsonOperatorSpec.hs": ("covered", "JSON/composite/array path select/filter/order is unit/e2e/fixture covered."),
    "Query/MultipleSchemaSpec.hs": ("covered", "Accept-Profile/Content-Profile schema selection is e2e covered."),
    "Query/NullsStripSpec.hs": ("covered", "Singular and null-stripped media types are e2e covered."),
    "Query/PgSafeUpdateSpec.hs": ("covered", "Enabled and disabled full-table UPDATE/DELETE behavior is upstream-fixture covered; enabled mode uses the official test.load_safeupdate pre-request trigger with a local no-op loader for test images without the pg_safeupdate library."),
    "Query/PlanSpec.hs": ("covered", "Plan text/json media types and strict fixture plan_json bytes are gated."),
    "Query/PostGISSpec.hs": ("covered", "application/geo+json relation, empty/missing geometry, explicit geometry select, embeds, RPC, mutation representation, and OpenAPI geometry formats are fixture-covered."),
    "Query/Preferences/HandlingSpec.hs": ("covered", "Strict/lenient preference handling and invalid preference paths are unit/e2e covered."),
    "Query/Preferences/MaxAffectedSpec.hs": ("covered", "Prefer max-affected for mutations and RPC is unit/e2e covered."),
    "Query/Preferences/TimezoneSpec.hs": ("covered", "Prefer timezone success/error behavior is e2e covered."),
    "Query/QueryLimitedSpec.hs": ("covered", "DB_MAX_ROWS hard caps for reads and set-returning RPC are native/unit/e2e covered."),
    "Query/QuerySpec.hs": ("partial", "All currently extracted HTTP source expectations from QuerySpec are replayed by upstream-source-conformance, and scripts/upstream-wai-conformance.sh can run the real Haskell/WAI proxy runner with local ghc/cabal or Docker fallback. Full exact spec-runner runtime parity is not part of the default local gate."),
    "Query/RangeSpec.hs": ("covered", "Native and legacy range/count semantics are unit/e2e/fixture covered."),
    "Query/RawOutputTypesSpec.hs": ("covered", "CSV, singular, null-stripped, plan, and custom raw output handlers are e2e covered."),
    "Query/RelatedQueriesSpec.hs": ("covered", "Official related order, one-to-one JSONB related order, embedded related order, to-one/to-many/many-to-many/null embed conditions, cross-embed OR, column-name disambiguation, whole-row null checks, and exact/planned/estimated count variants are upstream-fixture covered."),
    "Query/RpcSpec.hs": ("partial", "All currently extracted HTTP source expectations from RpcSpec are replayed by upstream-source-conformance, including manual liftIO status/body/header assertions, and scripts/upstream-wai-conformance.sh can run the real Haskell/WAI proxy runner with local ghc/cabal or Docker fallback. Full exact spec-runner runtime parity is not part of the default local gate."),
    "Query/ServerTimingSpec.hs": ("covered", "PGRST_SERVER_TIMING_ENABLED output is unit-covered and upstream fixture-covered for relation/OPTIONS metrics."),
    "Query/SingularSpec.hs": ("covered", "Singular object success/missing paths are e2e and fixture covered."),
    "Query/SpreadQueriesSpec.hs": ("covered", "To-one and to-many/many-to-many spread output plus to-many spread aggregate PGRST127 failures are e2e/full-WAI covered."),
    "Query/UnicodeSpec.hs": ("covered", "Unicode schema/table/column read, insert return=representation, committed readback, and delete are upstream-fixture covered against the official Arabic fixture."),
    "Query/UpdateSpec.hs": ("covered", "PATCH update and mutation representation/error behavior is e2e covered."),
    "Query/UpsertSpec.hs": ("covered", "POST/PUT upsert behavior is e2e covered."),
    "RollbackSpec.hs": ("covered", "DB_TX_END commit/rollback/override semantics are e2e covered."),
    "RpcPreRequestGucsSpec.hs": ("covered", "DB_PRE_REQUEST and response/status/header GUC paths are e2e covered."),
}

unclassified = [spec for spec in specs if spec not in coverage]
stale = [spec for spec in coverage if spec not in specs]
if unclassified or stale:
    if unclassified:
        print("unclassified upstream specs:", file=sys.stderr)
        for spec in unclassified:
            print(f"  - {spec}", file=sys.stderr)
    if stale:
        print("stale coverage entries:", file=sys.stderr)
        for spec in stale:
            print(f"  - {spec}", file=sys.stderr)
    sys.exit(1)

counts = Counter(coverage[spec][0] for spec in specs)
lines = [
    "# Upstream Conformance Audit",
    "",
    f"- Generated: {datetime.now(timezone.utc).isoformat(timespec='seconds')}",
    f"- Upstream source: `{source}`",
    f"- Upstream Feature spec files: `{len(specs)}`",
    f"- Covered: `{counts['covered']}`",
    f"- Partial: `{counts['partial']}`",
    f"- Gap: `{counts['gap']}`",
    f"- Not applicable: `{counts['not_applicable']}`",
    "",
    "This audit is a harness inventory, not a substitute for running the upstream Haskell/WAI suite.",
    "It fails on unclassified upstream spec files so new upstream coverage cannot be missed silently.",
    "",
    "| Spec | Status | Evidence / Gap |",
    "|---|---:|---|",
]
for spec in specs:
    status, note = coverage[spec]
    lines.append(f"| `{spec}` | `{status}` | {note} |")

lines.extend([
    "",
    "## Current Hard Gaps",
    "",
])
for spec in specs:
    status, note = coverage[spec]
    if status == "gap":
        lines.append(f"- `{spec}`: {note}")
lines.extend([
    "",
    "## Partial Areas",
    "",
])
for spec in specs:
    status, note = coverage[spec]
    if status == "partial":
        lines.append(f"- `{spec}`: {note}")

report.write_text("\n".join(lines) + "\n")

print(f"upstream conformance audit written to {report}")
print(
    "summary: "
    f"total={len(specs)} covered={counts['covered']} partial={counts['partial']} "
    f"gap={counts['gap']} not_applicable={counts['not_applicable']}"
)

if fail_on_gap and (counts["partial"] or counts["gap"]):
    print("FAIL_ON_GAP=true and upstream conformance is not complete", file=sys.stderr)
    sys.exit(1)
PY
