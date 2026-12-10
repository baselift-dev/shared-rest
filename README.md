# shared-rest

`shared-rest` is a Go implementation of a Supabase-compatible REST data plane for shared, multiple-project-aware runtimes. It provides a PostgREST-compatible HTTP surface while keeping tenant routing and isolation explicit.

The project is being prepared for a future public release. The source tree is not yet licensed for redistribution; see [Open-source readiness](docs/open-source-readiness.md) before publishing or accepting external contributions.

## What It Implements

- Multiple project resolution from `/p/<project_ref>/rest/v1/...`, `X-Supabase-Project-Ref`, or `x-project-ref`.
- Per-project database DSN construction using `tenant_<project_ref>` by default or a JSON registry / DSN template. When `PROJECT_REGISTRY_FILE` is set, it is authoritative: unknown and inactive projects fail closed before any database connection is attempted.
- Optional runtime refresh for JSON project registry changes. If a refreshed project changes DSN, the tenant pool is replaced and the schema cache is isolated by DSN fingerprint.
- Per-project JWT verification using Supabase shared secret derivation, optional audience validation, configurable PostgREST-style role-claim JSPath, and optional JWKS-backed verification:

  ```text
  base64url(HMAC-SHA256(master, "supabase-shared-project-jwt:" + project_ref))
  ```

- Per-request transaction context:
  - `request.jwt.claims`
  - `request.jwt.claim.role`
  - `request.method`
  - `request.path`
  - `request.headers`
  - `request.cookies`
  - `app.settings.tenant_id`
  - configured `app.settings.*` from `APP_SETTINGS` / `PGRST_APP_SETTINGS`
  - `set local role <jwt-role>`
  - optional `TENANT_GUARD_SQL`, defaulting to `select auth.tenant_guard()`
- PgBouncer transaction-pooling compatibility: pgx prepared statement and description caches are disabled.
- Kubernetes-friendly health endpoints: `/health` and `/ready` fail during graceful drain, while `/live` remains a process liveness check. `/metrics` exposes Prometheus counters for request totals, status codes, in-flight requests, response bytes, tenant pools, connection acquisition, evictions, overload, read retries, and retry-circuit rejections.
- Tenant pool leases prevent eviction or replacement from closing a pool while a request is using it. Bounded per-tenant queues, optional global DB concurrency, acquire timeouts, transient-only read retries, a retry budget, and per-project circuit breakers provide explicit overload behavior.
- Docker release builds exclude local binaries, logs, temp files, and env files from the build context.
- Per-project schema cache with TTL and an optional authenticated active reload endpoint:
  - exposed tables/views and columns
  - primary keys
  - foreign-key relationships
  - inverse relationships
  - many-to-many junction relationships
  - computed relationships from stable one-argument composite functions
  - RPC metadata
- REST relation surface:
  - `GET` / `HEAD`
  - `POST`
  - `PATCH`
  - `PUT`
  - `DELETE`
  - `OPTIONS`
- RPC surface:
  - `GET` / `HEAD /rpc/<function>`
  - `POST /rpc/<function>`
- Query features:
  - `select`
  - embedded select: `select=id,owner(id,name),items(*)`
  - relationship planning from PostgreSQL foreign keys
  - to-one, to-many, and many-to-many JSON embedding through lateral joins
  - `!inner` embedded relationship filtering and `rel=is.null` / `rel=not.is.null` null-embed filters for to-one, to-many, and spread embeds
  - empty embeds such as `select=id,owner()` for filtering without projecting the embedded resource
  - to-one, to-many, and many-to-many spread embeds, plus to-one spread aggregate hoisting; to-many and many-to-many spread aggregate attempts fail with upstream-style `PGRST127`
  - set-returning RPC embedding when the function returns an exposed composite/table type
  - embedded filters/order/limit/offset such as `items.order=id.desc`
  - JSON/composite/array path select/filter/order such as `metadata->>status`
  - Unicode PostgreSQL schema, table, and column identifiers, quoted safely through the same SQL builder path as ASCII identifiers
  - filters: `eq`, `neq`, `gt`, `gte`, `lt`, `lte`, `like`, `ilike`, `match`, `imatch`, `is`, `isdistinct`, `in`, range/array operators, `any`/`all` quantifiers, and full text search with schema-cache-aware `tsvector` column handling
  - nested `or=(...)`, `and=(...)`, `not.or=(...)`, and `not.and=(...)`
  - `order`, including JSON path order and to-one related order such as `order=projects(name)`
  - `limit`, `offset`, `Range-Unit: items` plus `Range: 0-9`, and legacy `Range: items=0-9`, including upstream-style `Content-Range`, header override, empty range, negative offset no-op, mutation `Content-Range` semantics, and `PGRST103` unsatisfiable range behavior
  - bodyless `HEAD` responses for health, relation, RPC, and error paths while preserving status and headers
  - aggregate select for `count()`, `sum()`, `avg()`, `min()`, `max()`, grouping by non-aggregate selected fields
  - aggregates are off by default, as in PostgREST; with `DB_AGGREGATES_ENABLED=false` aggregate functions are rejected with upstream `PGRST123`
  - `Prefer: count=none|exact|planned|estimated`, where `none` suppresses total-count planning, planned uses PostgreSQL `EXPLAIN (FORMAT JSON)` row estimates, estimated switches from exact to `max(exact, planned)` above `DB_MAX_ROWS`, and `DB_MAX_ROWS` also hard-caps returned read rows
  - `Prefer: return=minimal|representation|headers-only`, including primary-key `Location` generation for single-row inserts and upstream-style ignoring of `select` unless a mutation returns representation
  - `Prefer: resolution=merge-duplicates|ignore-duplicates`, defaulting to primary-key conflict targets when `on_conflict` is omitted
  - `db-pre-request = test.load_safeupdate` / `load_safeupdate` safe-update mode rejects full-table `PATCH` / `DELETE` without a root `WHERE` filter using upstream SQLSTATE `21000` envelopes
  - `Prefer: missing=default` for insert/update column defaults, `Prefer: max-affected=<n>` with upstream-style `handling=strict` enforcement on mutations and set-returning RPC plus scalar/void RPC `PGRST128`, `handling=lenient` ignore behavior, `Prefer: timezone=<name>` backed by `pg_timezone_names`, `DB_TX_END` backed `tx=commit|rollback` transaction preferences, plan-scoped canonical `Preference-Applied`, and `PGRST122` invalid-preference errors for unknown preferences, malformed `max-affected`, and invalid `timezone`
  - database-set `response.headers` and `response.status` GUC overrides, including duplicate response headers, header replacement, and upstream `PGRST111` / `PGRST112` validation errors
- Media/content negotiation:
  - `Accept: application/json`
  - `Accept: text/csv`
  - `Content-Type: text/csv` for bulk `POST` inserts, including upstream `NULL` literal handling and `PGRST102` malformed CSV errors
  - `Content-Type: application/x-www-form-urlencoded` for relation mutations and named RPC arguments
  - upstream-style mutation payload errors for empty/invalid JSON, non-uniform JSON arrays, and unsupported explicit `Content-Type`
  - `Accept: application/vnd.pgrst.object+json`
  - `Accept: application/vnd.pgrst.object+json;nulls=stripped`
  - `Accept: application/vnd.pgrst.array+json;nulls=stripped`
  - `Accept: application/geo+json` for PostGIS geometry rows, including FeatureCollection output, empty feature sets, missing-geometry errors, explicit geometry selects, embeds, RPC returns, and mutation representations
  - `Accept: application/vnd.pgrst.plan+text`
  - `Accept: application/vnd.pgrst.plan+json; for="application/json"; options=verbose|settings|buffers|wal|analyze`, including upstream vendor `Content-Type` parameters for `for` and `options`
  - plan output is off by default, as in PostgREST; with `DB_PLAN_ENABLED=false` plan media types are rejected with upstream `406/PGRST107`
  - PostgreSQL custom media handlers discovered from media-domain aggregate handlers for relation reads, set-returning RPC, mutation representations, and media-domain scalar RPC returns, for example `Accept: text/plain`
- RPC payload parity:
  - single unnamed `json` / `jsonb` parameters receive the raw JSON request body
  - single unnamed `text` parameters receive raw `Content-Type: text/plain` request bodies
  - single unnamed `xml` parameters receive raw `Content-Type: text/xml` request bodies
  - single unnamed `bytea` parameters receive raw `Content-Type: application/octet-stream` request bodies
  - overloaded JSON RPCs prefer exact no-arg or named-argument matches before falling back to a single unnamed raw JSON parameter
  - overloaded RPCs understand PostgreSQL default arguments and allow optional named parameters to be omitted
  - ambiguous raw JSON/jsonb fallback candidates return upstream-style `PGRST203`
  - scalar RPC return values are emitted as bare JSON values instead of wrapped one-column row arrays
  - single `OUT` / `INOUT` scalar RPC returns are wrapped with the output parameter name, table-returning `OUT` parameters use row-object output, and `void` RPC responses use upstream-style `204 No Content`
  - GET and form-urlencoded RPC repeated parameters follow upstream semantics: non-variadic arguments use the last value, while variadic arguments receive all values as an array; a single variadic string argument is normalized to a one-item array
- `Accept-Profile` / `Content-Profile` schema selection with `Content-Profile` response echo when a profile header is used.
- Single-row `PUT` upsert with upstream-style primary-key filter restrictions, only-primary-key table behavior, and `PGRST105`, `PGRST114`, and `PGRST115` errors.
- Embedded representation for `POST`, `PATCH`, `PUT`, and `DELETE` when `Prefer: return=representation` is used.
- Root Swagger/OpenAPI v2 metadata document with tables, columns, enum labels, table body parameter refs, primary-key and foreign-key descriptions, schema-comment info metadata, view key dependency inference, `follow-privileges` / `ignore-privileges` output modes, relation paths, RPC paths, variadic RPC query parameters, and native v12-compatible type/default formatting; `OPENAPI_MODE=disabled` returns upstream `404/PGRST126`, `OPENAPI_SERVER_PROXY_URI` controls host/scheme/basePath metadata, and `DB_ROOT_SPEC=<routine>` routes the root endpoint to an RPC root spec.
- Upstream-style PostgREST error envelopes for the implemented request surface, including `PGRST105`, `PGRST106`, `PGRST107`, `PGRST108`, `PGRST114`, `PGRST115`, `PGRST116`, `PGRST117`, `PGRST118`, `PGRST124`, `PGRST125`, `PGRST128`, `PGRST200`, `PGRST201`, `PGRST205`, JWT `PGRST300-303`, and upstream PostgreSQL SQLSTATE-to-HTTP mappings such as `23503`/`23505 -> 409`, `42P01`/`42883 -> 404`, `25006 -> 405`, authenticated/anonymous `42501 -> 403/401`, and connection/resource failures to `503`, with `Proxy-Status` error headers.
- Database-raised custom errors: SQLSTATE `PTxyz` maps to HTTP `xyz`, invalid `PTxxx` status suffixes preserve the database error body while returning `500`, and SQLSTATE `PGRST` can set custom error body fields, status, and response headers. Invalid `PGRST` raise JSON returns upstream `PGRST121`.
- Upstream-style response cache headers: API responses include `Vary: Accept, Prefer, Range`, merged with CORS `Origin` when applicable; relation reads also emit canonical `Content-Location`. DB functions and triggers can set `response.headers` / `response.status` GUCs to override response headers and status.

## Build And Test

```bash
make test
make build
```

Run the full local release gate before publishing an image:

```bash
make verify
```

Build and smoke-test a local release candidate image before publishing. This writes an auditable JSON summary and Markdown report under `tmp/release-candidate-<tag>.*`; it does not push to a registry:

```bash
make release-candidate
```

Production EKS nodes are `arm64`; for production candidates, pin both the build platform and the expected inspect platform so the candidate cannot silently drift to the wrong architecture:

```bash
PLATFORM=linux/arm64 EXPECTED_IMAGE_PLATFORM=linux/arm64 make release-candidate
```

Generate a registry publish plan for the latest release candidate. This is a dry run by default and verifies that the local Docker image still matches the release-candidate JSON and current source digest before writing `tmp/publish-candidate-plan.*`:

```bash
TARGET_IMAGE=registry/shared-rest:tag EXPECTED_IMAGE_PLATFORM=linux/arm64 make publish-candidate
```

To actually tag and push the local candidate image, set `CONFIRM_PUSH=true`; leave rollout as a separate platform step:

```bash
TARGET_IMAGE=registry/shared-rest:tag EXPECTED_IMAGE_PLATFORM=linux/arm64 CONFIRM_PUSH=true make publish-candidate
```

After publishing an image, verify the registry reference exists before rollout or live signoff. AWS ECR references use `aws ecr describe-images`; other registries use `docker manifest inspect`:

```bash
IMAGE=registry/shared-rest:tag make registry-image-check
```

Generate the post-publish rollout and live signoff command plan. This is read-only: it verifies the local candidate metadata and writes `tmp/production-rollout-plan.*` with the publish, rollout, platform, pod-smoke, live regression, live load, production signoff, and final audit commands. The rollout commands in the report are external write operations and must be run only after release approval:

```bash
TARGET_IMAGE=registry/shared-rest:tag \
EXPECTED_IMAGE_PLATFORM=linux/arm64 \
KUBE_CONTEXT=arn:aws:eks:region:account:cluster/name \
EXPECTED_GLOBAL_PROXY_IMAGE=registry/global-proxy:tag \
BASE_URL=https://host/p/<project-ref>/rest/v1 \
AUTH_BEARER=<jwt> \
make production-rollout-plan
```

After the image has been published and rolled out, collect fresh read-only evidence for the target tag. This runs registry, platform, pod smoke, live regression/load, signoff, and final audit gates when the required inputs are available. Missing live inputs are recorded as explicit skip evidence so stale logs cannot accidentally satisfy the audit:

```bash
TARGET_IMAGE=registry/shared-rest:tag \
EXPECTED_IMAGE_PLATFORM=linux/arm64 \
KUBE_CONTEXT=arn:aws:eks:region:account:cluster/name \
EXPECTED_GLOBAL_PROXY_IMAGE=registry/global-proxy:tag \
BASE_URL=https://host/p/<project-ref>/rest/v1 \
AUTH_BEARER=<jwt> \
make production-evidence
```

The local smoke script starts the service and verifies health/readiness endpoints without touching PostgreSQL:

```bash
make smoke
```

The local PostgreSQL e2e script starts a temporary Docker PostgreSQL container and verifies embedded select, to-one, to-many, many-to-many, computed relationships, to-one/to-many spread output, to-many spread aggregate `PGRST127`, schema-cache-aware `tsvector` full text search across relation, embedded, and set-returning RPC reads, mutation representation, mutation `Content-Range`, non-representation mutation `select` ignoring, `return=headers-only` insert `Location`, single-row `PUT` upsert insert/update/error semantics, only-primary-key `PUT`, default-primary-key `POST` upsert, `Prefer: missing=default` update defaults, plan-scoped `Preference-Applied` filtering, RPC including single unnamed raw JSON/text/XML/octet-stream payloads, overloaded no-arg/named-before-raw JSON selection, default-argument overload selection, scalar return values, scalar GET RPC, repeated non-variadic and variadic RPC arguments, set-returning RPC `max-affected` `PGRST124`, scalar/void RPC `max-affected` `PGRST128`, database-set `response.headers` / `response.status` overrides plus `PGRST111` / `PGRST112` response-GUC error paths, SQLSTATE `PTxyz` and `PGRST` custom DB error paths, native and legacy range/count response headers including `count=none`, bodyless `HEAD` response semantics, cache variation headers, strict/lenient preference handling, malformed `max-affected` errors, `Prefer: timezone` success/error behavior, transaction override commit/rollback persistence, CSV input/output including payload error semantics, form-urlencoded payloads, PostgreSQL custom media handlers, singular JSON, null stripping, `EXPLAIN` plan output and vendor plan `Content-Type`, profile headers, upstream-style `OPTIONS` Allow headers for relations, root, stable RPC, volatile RPC, and unknown resources, Swagger/OpenAPI v2, and `DB_ROOT_SPEC` root routine output. The smoke script also verifies the upstream `PGRST123` aggregate-disabled, `406/PGRST107` plan-disabled, and `404/PGRST126` OpenAPI-disabled error paths:

```bash
make e2e
```

The local load script starts a temporary PostgreSQL container and verifies concurrent authenticated embedded reads with p95/p99 latency gates and a JSON summary in `tmp/local-load-summary.json`:

```bash
make load
```

Run the heavier local pressure gate before image publication or rollout validation. It uses the same workload with higher defaults, while still allowing `REQUESTS`, `CONCURRENCY`, `P95_MAX_SECONDS`, `P99_MAX_SECONDS`, and `LOAD_SUMMARY` overrides:

```bash
make pressure
```

Run the local live-regression harness to validate the read-only data-plane checks against a temporary local project fixture:

```bash
make local-live-regression
```

Run the same read-only checks against a deployed shared-rest data plane after rollout by pointing `BASE_URL` at the project REST base URL and passing either `AUTH_BEARER`, `AUTH_HEADER`, and/or `APIKEY`:

```bash
BASE_URL=https://host/p/<project-ref>/rest/v1 \
AUTH_BEARER=<jwt> \
make live-regression
```

The deployed live-regression target writes `tmp/live-regression-prod.txt` by default so `make production-audit` can consume the standalone evidence.

Run the same fixture locally with the reusable live load gate enabled:

```bash
make local-live-load
```

Run the read-only live load gate against a deployed shared-rest data plane after rollout. `URL` can be supplied directly, or `BASE_URL` plus `PATH_QUERY` can be used:

```bash
BASE_URL=https://host/p/<project-ref>/rest/v1 \
AUTH_BEARER=<jwt> \
REQUESTS=1200 \
CONCURRENCY=48 \
make live-load
```

Run the read-only platform readiness report against the current Kubernetes context:

```bash
make platform-readiness
```

For production signoff, make the platform check strict and pin the expected context/images. Use `KUBE_CONTEXT` to validate a specific context without changing the kubeconfig current context. In strict mode, missing namespaces or deployments, image drift, insufficient pod node spread, or endpoint failures return a non-zero exit. `PUBLIC_HEALTH_URL` is optional because the public global-proxy host may not expose a process-level `/health`; the data-plane health path is covered by `make live-regression` against a project REST base URL.

```bash
KUBE_CONTEXT=arn:aws:eks:region:account:cluster/name \
STRICT=true \
EXPECTED_CONTEXT=arn:aws:eks:region:account:cluster/name \
DATA_NAMESPACES="supabase-shard-001 supabase-shard-002 supabase-shard-003" \
EXPECTED_SHARED_REST_IMAGE=registry/shared-rest:tag \
EXPECTED_GLOBAL_PROXY_IMAGE=registry/global-proxy:tag \
MIN_SHARED_REST_NODE_SPREAD=2 \
MIN_GLOBAL_PROXY_NODE_SPREAD=2 \
PUBLIC_STATUS_URL=https://supabase-api.example.com/platform/status \
make platform-readiness-strict
```

Run the read-only shared-rest pod smoke against a deployed cluster when you need to verify the actual process endpoints behind each shard deployment. It uses temporary local `kubectl port-forward` sessions and checks `/health`, `/ready`, `/live`, and `/metrics` without reading secrets or modifying Kubernetes objects:

```bash
KUBE_CONTEXT=arn:aws:eks:region:account:cluster/name \
DATA_NAMESPACES="supabase-shard-001 supabase-shard-002 supabase-shard-003" \
make platform-shared-rest-smoke
```

Run the local production signoff wrapper before publishing an image. It chains the local release gate, conformance gate, pressure gate, local live-regression harness, and local live-load harness, writing the combined report and current source digest to `tmp/production-signoff-local.txt`. Set `RUN_FULL_WAI=true` when you also want to include the full upstream Haskell/WAI runtime matrix in the same wrapper run; the full WAI runtime log also records the current source digest.

```bash
make production-signoff-local
RUN_FULL_WAI=true make production-signoff-local
```

Run the HIGH/CRITICAL vulnerability gate for a release candidate image before rollout. By default it uses the latest `tmp/release-candidate-*.json`; set `IMAGE` or `RELEASE_CANDIDATE_JSON` to pin a specific candidate.

```bash
make security-scan
```

Run the live production signoff wrapper only after the target image has been rolled out. It requires the deployed REST base endpoint, auth, expected Kubernetes context, and expected image tags, then runs strict platform readiness, live data-plane regression, and live load after the local release/conformance/pressure gates. `URL` is accepted only for load-only runs; the default full live signoff includes live regression, so it requires `BASE_URL`.

```bash
BASE_URL=https://host/p/<project-ref>/rest/v1 \
AUTH_BEARER=<jwt> \
KUBE_CONTEXT=arn:aws:eks:region:account:cluster/name \
EXPECTED_CONTEXT=arn:aws:eks:region:account:cluster/name \
DATA_NAMESPACES="supabase-shard-001 supabase-shard-002 supabase-shard-003" \
EXPECTED_SHARED_REST_IMAGE=registry/shared-rest:tag \
EXPECTED_GLOBAL_PROXY_IMAGE=registry/global-proxy:tag \
PUBLIC_STATUS_URL=https://supabase-api.example.com/platform/status \
REQUESTS=1200 \
CONCURRENCY=48 \
make production-signoff
```

Audit all local and live evidence files before calling the production goal complete. This command is read-only and fails until release-candidate, expected image platform, full upstream WAI, security scan, registry, platform, pod smoke, live regression, live load, and source-digest-matched local/live signoff evidence all pass for the same target:

```bash
make production-audit
```

Generate the final production handoff report after local and read-only evidence collection. This is read-only and writes `tmp/production-handoff.*` with the current release candidate, source digest match, audit status, missing inputs, required external write commands, read-only validation commands, a machine-readable completion checklist, and evidence file checksums:

```bash
make production-handoff
```

The container smoke gate builds `shared-rest:local`, starts the image, and verifies `/health`, `/ready`, `/live`, `/metrics`, and disabled aggregate/plan/OpenAPI error paths:

```bash
make container-smoke
```

The P0/P1 local Docker regression verifies authoritative registry rejection, non-transient retry suppression, concurrent multi-tenant pool eviction, queue overload behavior, and OpenAPI metadata parity. It writes JSON, Markdown, and service logs under `tmp/p0-p1-regression-<run-id>`:

```bash
make p0-p1-regression
```

The native conformance harness starts a temporary PostgreSQL database, native `postgrest/postgrest:v12.2.3`, and the local Go service, then compares representative response bodies and headers:

```bash
make native-conformance
```

The upstream fixture conformance harness loads the official PostgREST fixture schema, compares the local service with `postgrest/postgrest:v12.2.3` where that version is behavior-compatible, and asserts current upstream source expectations for known version-drift cases:

```bash
make upstream-fixture-conformance
```

The upstream source conformance gate replays the broad extracted `QuerySpec`/`RpcSpec` HTTP corpus and fails if extraction skips any upstream HTTP case, if any extracted case is missing a parsed upstream source expectation, or if any parsed upstream source expectation regresses. Native-v12 response differences are still reported separately because some current upstream source expectations intentionally differ from `postgrest/postgrest:v12.2.3`:

```bash
make upstream-source-conformance
```

The explicit v12 compatibility gate starts shared-rest with `POSTGREST_COMPAT_PROFILE=v12`, replays the same 510-case corpus against native `postgrest/postgrest:v12.2.3`, requires zero unexpected differences, and writes `tmp/upstream-v12-compat-report.json`. The native/shared soak harness also defaults to the v12 profile and compares the complete parsed OpenAPI document and media type rather than accepting shape-only metadata parity:

```bash
make upstream-v12-compat
```

The upstream conformance audit inventories `test/spec/Feature/**/*.hs` from `POSTGREST_SOURCE_DIR` and writes `tmp/upstream-conformance-audit.md`, failing if a new upstream spec file is not classified:

```bash
make upstream-conformance-audit
make conformance
```

An optional upstream Haskell/WAI proxy runner can execute the real upstream `QuerySpec`/`RpcSpec` modules, or the full upstream `Feature` suite, through `hspec-wai` against running shared-rest HTTP servers. It uses a local `ghc`/`cabal` toolchain when available and falls back to a Docker-based Haskell runner with the required `libpq` build dependencies:

```bash
SHARED_REST_BASE_URL=http://127.0.0.1:3000/p/demo/rest/v1 make upstream-wai-conformance
make upstream-wai-conformance-full-build
make upstream-wai-conformance-full-local-smoke
make upstream-wai-conformance-full-local
SHARED_REST_BASE_URL=http://127.0.0.1:3000/p/demo/rest/v1 make upstream-wai-conformance-full
./scripts/upstream-wai-conformance.sh --generate-only --scope full
```

Full runtime execution accepts optional `SHARED_REST_BASE_URL_*` profile URLs for upstream configs such as max-rows, OpenAPI disabled/security/proxy, no-anon/no-JWT, asymmetric JWT, extra search path, multiple schema, plan, observability, server timing, aggregate-enabled, timezone-disabled, transaction rollback, and pg-safeupdate. Unset profile URLs fall back to `SHARED_REST_BASE_URL`, which intentionally exposes config drift.

`make upstream-wai-conformance-full-local` starts a local PostGIS fixture database, loads upstream PostgREST fixtures, launches the shared-rest profile matrix, and writes the full runtime log plus current source digest to `tmp/upstream-wai-full.latest.log`. The smoke target only verifies that every profile can boot and answer health/root reachability.

For a non-gating diagnostic replay that reports native-v12 response differences without failing on them, run:

```bash
UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_DIFF=false make upstream-spec-http-diff
```

Current source-conformance result: `510` extracted examples, `473` native-v12-identical or source-only passes, `37` native-v12 differences, `0` skipped, and `510/510` parsed upstream source expectations passing with `0` missing source expectations and `0` source expectation failures. Four same-DB side-effect counter/reset examples run in source-only mode to avoid native/shared interference on a shared fixture database. All remaining native-v12 differences are current upstream source versus `postgrest/postgrest:v12.2.3` version differences. The local conformance gate is `make conformance`, which now runs native-v12 representative conformance, current-source expectation replay, and the upstream coverage audit. The full upstream WAI runtime matrix is passing locally: the 2026-08-01 `make upstream-wai-conformance-full-local` run reported `1316` examples, `0` failures, and `1` upstream-pending example.

## Run Locally

For health and routing smoke checks:

```bash
AUTH_REQUIRED=false \
DB_HOST=127.0.0.1 \
DB_USER=postgres \
TENANT_GUARD_SQL= \
go run ./cmd/shared-rest
```

For database-backed requests, point the service at PostgreSQL/PgBouncer and create the expected tenant DB, roles, grants, RLS policies, and optional `auth.tenant_guard()` function.

Example request:

```bash
curl -i \
  -H "Authorization: Bearer $PROJECT_JWT" \
  "http://127.0.0.1:3000/p/demo/rest/v1/widgets?select=id,name&id=eq.1"
```

## Configuration

See `.env.example` for the main environment variables.

The most important production settings are:

- `POSTGREST_COMPAT_PROFILE`: compatibility target, either `v12` (default) or `v15`. `v12` preserves PostgREST 12.2.3 response/planner details, the released version Supabase runs. `v15` tracks the checked-out PostgREST v15 pre-release source behavior. A registry row can override this per project with `compat_profile`; profile is part of the schema-cache key, so projects using different profiles cannot share schema metadata.
- `JWT_SECRET`: PostgREST-style single-project default JWT secret. `PGRST_JWT_SECRET` is accepted as an alias.
- `SHARED_JWT_MASTER_SECRET`: shared multi-project master secret used to derive per-project secrets when the registry row does not define `jwt_secret` and `JWT_SECRET` is unset. Required when `AUTH_REQUIRED=true` unless `JWT_SECRET`, `JWT_JWKS`, or `PGRST_JWT_JWKS` is configured.
- `JWT_AUD`: optional comma-separated allowed JWT audiences. `PGRST_JWT_AUD` is accepted as a PostgREST-style alias.
- `JWT_ROLE_CLAIM_KEY`: optional claim path used for database role resolution, defaulting to `role`; PostgREST-style object keys, quoted keys, array indexes, string slices, and first-match array filters such as `.app_metadata.roles[?(@ == "service_role")]` are accepted. `PGRST_JWT_ROLE_CLAIM_KEY` is accepted as a PostgREST-style alias.
- `JWT_SECRET_IS_BASE64`: decodes explicit per-project registry JWT secrets before verification. `PGRST_JWT_SECRET_IS_BASE64` is accepted as a PostgREST-style alias.
- `JWT_JWKS` / `JWT_JWKS_FILE`: optional inline JWK/JWKS JSON or file path. Supported verification algorithms are `HS256/384/512` for `oct`, `RS256/384/512` and `PS256/384/512` for RSA, `ES256/384/512` for EC, and `EdDSA` with Ed25519 or Ed448 for OKP keys. `PGRST_JWT_JWKS` / `PGRST_JWT_JWKS_FILE` are accepted as PostgREST-style aliases.
- `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_SSLMODE`: used when no DSN template is configured.
- `DATABASE_URL_TEMPLATE`: optional DSN template. Supports `{project_ref}`, `{db_name}`, `{db_user}`, `{db_password}`.
- `DB_EXTRA_SEARCH_PATH`: optional comma-separated schemas appended to the request schema when setting local `search_path`; defaults to `public`, matching PostgREST's `db-extra-search-path`. `PGRST_DB_EXTRA_SEARCH_PATH` is accepted as a PostgREST-style alias.
- `PROJECT_REGISTRY_FILE`: optional authoritative JSON registry with per-project DSN/JWT overrides. When configured, unknown projects return `404` and inactive projects return `403` before DSN derivation or database access; omit it only when dynamic single/local project derivation is intentional.
- `PROJECT_REGISTRY_REFRESH_INTERVAL`: optional duration such as `30s`; when set above zero, requests refresh `PROJECT_REGISTRY_FILE` after the interval and fail closed if the refreshed file is invalid.
- `DB_MAX_ROWS`: hard cap for rows returned by read and set-returning RPC responses, and threshold for `Prefer: count=estimated`; counts at or below the threshold use exact count, larger counts use the greater of exact and planned estimates. `PGRST_DB_MAX_ROWS` is accepted as a PostgREST-style alias.
- `DB_TIMEZONE_ENABLED`: enables `Prefer: timezone=<name>` validation through PostgreSQL `pg_timezone_names`; defaults to `true`. `PGRST_DB_TIMEZONE_ENABLED` is accepted as a PostgREST-style alias.
- `DB_TX_END`: controls transaction ending behavior. Supported values are `commit` (default), `commit-allow-override`, `rollback`, and `rollback-allow-override`; override modes apply `Prefer: tx=commit|rollback` and echo it in `Preference-Applied`. `PGRST_DB_TX_END` is accepted as a PostgREST-style alias.
- `DB_AGGREGATES_ENABLED`: enables aggregate functions in `select`; defaults to `false`, as in PostgREST, because an aggregate can scan a whole table. When disabled, aggregate functions are rejected with upstream `PGRST123`. `PGRST_DB_AGGREGATES_ENABLED` is accepted as a PostgREST-style alias.
- `DB_PLAN_ENABLED`: enables PostgREST plan media types; defaults to `false`, as in PostgREST, because plans expose query shapes and `analyze` runs the query. When disabled, `application/vnd.pgrst.plan` is rejected with upstream `406/PGRST107`. `PGRST_DB_PLAN_ENABLED` is accepted as a PostgREST-style alias.
- `OPENAPI_MODE`: accepts `follow-privileges` (default), `ignore-privileges`, or `disabled`; `disabled` rejects root OpenAPI metadata with upstream `404/PGRST126`. `PGRST_OPENAPI_MODE` is accepted as a PostgREST-style alias.
- `OPENAPI_SECURITY_ACTIVE` and `OPENAPI_SERVER_PROXY_URI`: enable OpenAPI bearer security metadata and external host/scheme/basePath output. `PGRST_OPENAPI_SECURITY_ACTIVE` and `PGRST_OPENAPI_SERVER_PROXY_URI` are accepted as PostgREST-style aliases.
- `DB_ROOT_SPEC`: optional routine name used for root endpoint output, matching PostgREST `db-root-spec`; schema-qualified values are accepted and routed by routine name in the negotiated schema. `PGRST_DB_ROOT_SPEC` is accepted as a PostgREST-style alias.
- `DB_PRE_REQUEST`: optional PostgREST-style pre-request function name, converted to `select <function>()`; `DB_PRE_REQUEST_SQL` remains available for explicit SQL and takes precedence. `PGRST_DB_PRE_REQUEST` is accepted as a PostgREST-style alias.
- `DB_CHANNEL`, `DB_CHANNEL_ENABLED`, and `DB_CHANNEL_DSN`: optional PostgREST-style schema cache reload listener. Empty payloads and `reload schema` notifications on the configured channel clear in-process schema caches; `reload config` is recognized and ignored because shared-rest does not read DB-backed config. If `DB_CHANNEL_DSN` is omitted, `DEFAULT_PROJECT_REF` is used to resolve the listener DSN. `PGRST_DB_CHANNEL`, `PGRST_DB_CHANNEL_ENABLED`, and `PGRST_DB_CHANNEL_DSN` are accepted as aliases.
- `SERVER_TIMING_ENABLED`: emits PostgREST-style `Server-Timing` metrics when enabled. `PGRST_SERVER_TIMING_ENABLED` is accepted as a PostgREST-style alias.
- `SERVER_TRACE_HEADER`: optional PostgREST-style request trace header name. When set, the matching request header is echoed in the response. `PGRST_SERVER_TRACE_HEADER` is accepted as a PostgREST-style alias.
- `TENANT_POOL_MAX_CONNS`: per-project pgxpool max connections inside a pod; defaults to `10`, matching PostgREST's `db-pool`. `PGRST_DB_POOL` is accepted as a PostgREST-style alias. Use `DB_MAX_IN_FLIGHT` to cap the process-wide total.
- `TENANT_POOL_MAX_ENTRIES`: target max project pools cached per process. Active leased pools are never closed; the cache can temporarily exceed this target and converges after leases are released.
- `TENANT_POOL_MAX_WAITERS`: max queued requests per tenant beyond `TENANT_POOL_MAX_CONNS`; excess requests fail fast with `503/PGRST_GO_POOL_QUEUE_FULL`.
- `TENANT_POOL_ACQUIRE_TIMEOUT`: max time to wait for global DB capacity and a pgx connection; timeout returns `503/PGRST_GO_POOL_TIMEOUT`.
- `DB_MAX_IN_FLIGHT`: optional process-wide DB concurrency cap; `0` disables the global cap.
- `READ_RETRY_ATTEMPTS`: retry count for idempotent reads after explicitly transient PostgreSQL, connection, serialization, or deadlock errors.
- `READ_RETRY_BACKOFF` and `READ_RETRY_JITTER`: exponential retry backoff base and random jitter.
- `READ_RETRY_BUDGET_PER_SECOND`: process-wide retry budget; exhausted retries are suppressed.
- `READ_RETRY_CIRCUIT_FAILURES` and `READ_RETRY_CIRCUIT_OPEN`: consecutive transient-failure threshold and per-project circuit-open duration.
- `SCHEMA_CACHE_TTL`: per-project schema cache TTL.
- `SCHEMA_CACHE_MAX_ENTRIES`: max project schema caches kept per process.
- `SCHEMA_CACHE_RELOAD_TOKEN`: enables `POST /-/reload`; the token can be sent with `X-Shared-Rest-Reload-Token` or a bearer/apikey credential, and the endpoint clears in-process schema caches.
- `CORS_ALLOWED_HEADERS`: request headers allowed for browser preflight; defaults include `range` and `range-unit` for native PostgREST range pagination.
- `CORS_EXPOSE_HEADERS`: response headers exposed to browser clients; defaults include upstream PostgREST headers such as `Content-Location` and `Content-Range`, plus shared-runtime headers such as `Preference-Applied` and `Proxy-Status`.
- `TENANT_GUARD_SQL`: set to an empty value only for local non-Supabase tests.

## Registry Format

```json
{
  "projects": [
    {
      "ref": "demo",
      "db_name": "tenant_demo",
      "dsn": "postgres://authenticator:password@shared-pgbouncer:6432/tenant_demo?sslmode=disable",
      "jwt_secret": "optional-project-specific-secret",
      "schemas": ["public"],
      "compat_profile": "v12",
      "status": "active"
    }
  ]
}
```

If `dsn` is missing, it is derived from config. If `jwt_secret` is missing, it is derived from `SHARED_JWT_MASTER_SECRET`. Set `PROJECT_REGISTRY_REFRESH_INTERVAL` to enable runtime reloads without restarting the process.

`compat_profile` is optional. Omitted rows inherit the global `POSTGREST_COMPAT_PROFILE`, which defaults to `v12`. Unknown profile values fail registry load or refresh closed.

## Compatibility Notes

The default profile is `v12` (PostgREST 12.2.3). Compared with the explicit `v15` pre-release profile it changes only version-sensitive behavior, including v12 missing-relation/RPC envelopes, partition relationship planning, legacy FTS and `is.not_null` parsing, duplicate aliased-embed filter routing, RPC projection filtering, routine/table OID collision handling, invalid-path bodies, JWT signature-error text, omission of the v15 `Proxy-Status` error header, and v12 OpenAPI metadata. Configured security, tenant isolation, row caps, app settings, and pool controls remain active in both profiles.

The implementation plans embedded resources and media handlers from PostgreSQL catalog metadata rather than routing those requests to dedicated PostgREST. The supported shared-runtime surface now includes computed relationships, empty embeds, to-one spread embeds, to-one spread aggregate hoisting, null-embed filters, set-returning RPC embedding, raw single-unnamed RPC payloads for JSON/text/XML/bytea, overloaded RPC selection for no-arg/named/raw fallback and default arguments, scalar RPC return values including scalar GET RPC, single `OUT` / `INOUT` object wrapping, table-returning `OUT` parameter row output, void RPC `204` responses, repeated non-variadic and variadic RPC argument semantics, strict `max-affected` enforcement for mutations and set-returning RPC with scalar/void RPC `PGRST128`, aggregate select and aggregate-disabled `PGRST123` enforcement, JSON path select/filter/order, schema-cache-aware `tsvector` full text search, to-one related order, nested boolean logic, upstream-compatible top-level range and `Content-Location` response semantics, `DB_MAX_ROWS` hard row caps, `Prefer: count=none|exact|planned|estimated`, database-set response header/status GUC overrides, SQLSTATE `PTxyz` / `PGRST` custom DB errors including invalid `PTxxx` `500` mapping, upstream-style strict/lenient preference handling, plan-scoped `Preference-Applied`, non-representation mutation `select` ignoring, `missing=default` defaults on inserts and updates, CSV and form-urlencoded payloads, PostgREST vendor media types including Accept fallback across unknown media ranges, PostGIS `application/geo+json`, custom relation aggregate media handlers, custom scalar RPC media-domain returns, response-level plan/explain output and plan-disabled `PGRST107` enforcement, PostgREST-style `Server-Timing`, PostgREST-style trace header echo, upstream CORS preflight/exposed-header behavior, upstream-style `OPTIONS` Allow headers, Swagger/OpenAPI v2 metadata with native-style object/path/parameter refs, schema comments, view PK/FK dependency inference, enum labels, required-column handling, root path, proxy host/scheme/basePath, security definition naming, operation metadata, v12-compatible OpenAPI scalar/default/volatile RPC semantics, OpenAPI-disabled `PGRST126` enforcement, `DB_ROOT_SPEC` root routine output, profile negotiation, `JWT_SECRET` / `PGRST_JWT_SECRET` single-project JWT compatibility plus JWKS/audience/role-claim JWT verification including PostgREST-style role-claim JSPath object keys, array indexes, string slices, and first-match array filters, active schema-cache reload through `/-/reload` and DB `LISTEN/NOTIFY`, function `proconfig` settings application for RPC calls including begin-time transaction isolation, configurable `app.settings.*` GUCs via `APP_SETTINGS`, real `request.headers.authorization`, `request.headers.apikey`, and `request.cookies` GUC values while redacting only `request.headers.cookie`, and upstream-style error envelopes.

Unsupported filter operators and malformed advanced expressions fail closed with PostgREST-style error envelopes. To-many and many-to-many spread relationships return aligned spread arrays; to-many and many-to-many spread aggregates fail with upstream-style `PGRST127`.

`make native-conformance` compares a representative matrix against a native PostgREST container and marks known current-source versus v12 behavior drift explicitly. `make upstream-fixture-conformance` loads the official PostgREST fixture schema and passes the normalized HTTP subset, including EmbedDisambiguationSpec FK names/columns, recursive self-embeds, view-derived FKs, exposed internal junction views, hidden junction errors, homonym errors, RelatedQueriesSpec related orders/null embeds/cross-embed OR/count variants, PostGIS GeoJSON, CORS, trace headers, Server-Timing, AuthSpec privilege/JWT/pre-request behavior, no-anon auth behavior, no-superuser runtime behavior, asymmetric single-JWK RS256 auth, concurrent schema-cache error reads, ErrorSpec envelopes and hints, Unicode schema/table/column read-write behavior, pg-safeupdate enabled/disabled behavior, current-source `openapi_canonical`, and `plan_json`, against `postgrest/postgrest:v12.2.3` where that version is behavior-compatible; current upstream-only ErrorSpec/auth/concurrency/safeupdate assertions are checked directly against shared-rest. `make upstream-source-conformance` gates the broad extracted QuerySpec/RpcSpec source-expectation replay and reports 510 extracted examples, 473 native-v12-identical or source-only passes, 37 native-v12 differences, 0 skipped, 0 missing source expectations, and 510/510 parsed upstream source expectations passing after expanded Haskell helper extraction for parenthesized headers, Range/count helpers, `authHeaderJWT`, fixture byte bodies, side-effect source-only replay, and manual `liftIO` status/body/header assertions. The same pass covers Accept fallback, CSV default column order, single-project `PGRST_JWT_SECRET`, PostgREST-style JWT audience edge cases, and real `request.headers.authorization` GUC behavior. `make upstream-conformance-audit` inventories the upstream Haskell/WAI Feature spec files and currently classifies 50 files as 48 covered, 2 partial, and 0 hard gaps. `make upstream-wai-conformance` runs the default upstream QuerySpec/RpcSpec Haskell/WAI proxy suite, while `make upstream-wai-conformance-full-build` compiles the full upstream Feature-suite proxy runner through the Docker Haskell fallback. `make upstream-wai-conformance-full-local-smoke` boots the local profile matrix successfully; `make upstream-wai-conformance-full-local` now executes the full official upstream Haskell/WAI Feature-suite matrix locally with `1316` examples, `0` failures, and `1` upstream-pending example.
## Parity and 10-hour soak against PostgREST v12.2.3 (2026-11)

**Setup.** Two Docker Compose stacks on one shared 16 vCPU / 30 GiB host served the same two projects behind the same gateway routes (`/p/<project>/{auth,rest,storage,realtime,functions}/v1`): one built from the Go components, one from the upstream images (GoTrue v2.189.0, PostgREST v12.2.3, storage-api 1.73.0, Realtime v2.111.1, edge-runtime v1.76.2; one process per project where upstream is single-tenant). Both used the same PostgreSQL image (supabase/postgres 17.6.1), the same tenant bootstrap and fixtures and the same per-project JWT secrets. A functional suite of 331 checks per project (supabase-js 2.108, raw HTTP and WebSocket, the AWS S3 SDK, TUS 1.0.0) ran before, every 30 minutes during and after a 10-hour soak; every check records an observation (status codes, error codes, response shapes) that is compared between the stacks. The soak drove identical closed-loop traffic into both stacks (about 340 operations/s and 12.2 million operations per stack: REST CRUD and RPC, Storage upload/download/signed URL/remove, a function calling back into REST, Realtime change events and broadcasts, and a loop over the remaining API surface every ~10 s). Latencies below are client-side through the gateway, p50 unless stated, both projects combined.

**Functional.** 121 REST checks per project: filters (comparison, `like`/`ilike`, `in`, `is`, array `cs`/`ov`/`cd`, range `ov`/`sl`/`adj`, JSON paths, `fts`/`plfts`/`wfts`, `match`/`imatch`, `isdistinct`, `any`/`all` modifiers, nested `or`/`and`/`not`), ordering incl. JSON paths and related to-one columns, `limit`/`offset`, `Range`, exact and planned counts, embedding (to-one, to-many, many-to-many, `!inner`, anti-join, nested, spread), computed columns, views, CSV, single-object and `nulls=stripped` media types, `HEAD`/`OPTIONS`, the OpenAPI root, RPC (GET and POST, defaults, set-returning with filters, `RETURNS TABLE`, void, custom errors and `PTxxx` status codes, single unnamed JSON argument, variadic, request GUCs, `response.status`/`response.headers`), writes (all `return=` preferences, bulk JSON and CSV, `?columns=`, `missing=default`, upsert with `merge-duplicates`/`ignore-duplicates`, PUT by primary key, RLS, not-null/foreign-key/unique violations), and `Prefer` handling (`handling=strict`, `timezone`, `tx=rollback` disabled). All 121 pass; 110 observations are identical to PostgREST, 6 differ only in error message text and 5 differ (listed below). Three forged-token checks that only apply to the shared runtime (tenant claim of another project, missing tenant claim, spoofed project headers) pass as well.

Fixed in this round: `?columns=` with double-quoted identifiers, which supabase-js sends for every array `insert`/`upsert`, was rejected with `PGRST204`.

Known differences: expired or otherwise invalid JWTs answer `PGRST303` (v12: `PGRST301`); an unknown column in the request body answers `42703` (v12: `PGRST204`); roles outside the allow-list are rejected with 401 before the database is reached (v12 lets PostgreSQL answer 403/400); ordering an RPC result by a column that is not selected is accepted (v12 answers 400); a 416 carries no `Preference-Applied`; PUT returns `Content-Range`; a request without any credentials answers 401 under `AUTH_REQUIRED=true` where PostgREST would run as `anon`.

**Performance.** One process for both projects against two PostgREST processes; 1,187,733 of each hot-path operation and 1,059,956 batch deletes in 10 hours:

| Operation | shared-rest p50 / p95 (ms) | PostgREST p50 / p95 (ms) | p50 ratio |
|---|---:|---:|---:|
| Select (10 rows, ordered, RLS) | 2.99 / 5.02 | 2.53 / 3.99 | 1.18 |
| Insert (`return=representation`) | 4.50 / 16.7 | 3.72 / 16.4 | 1.21 |
| Update by key | 4.54 / 16.6 | 3.51 / 16.1 | 1.29 |
| RPC | 4.77 / 6.90 | 4.07 / 5.60 | 1.17 |
| Batch delete (`in` list) | 4.15 / 16.6 | 3.69 / 16.4 | 1.12 |
| Embed (books, authors, tags) | 3.27 / 5.07 | 2.96 / 4.77 | 1.10 |
| Filter + `count=exact` + range | 2.96 / 4.82 | 2.33 / 3.91 | 1.27 |
| CSV | 2.58 / 4.19 | 2.15 / 3.61 | 1.20 |

The extra 0.5–1 ms per request is the shared runtime's per-request work: project resolution, key derivation and `auth.tenant_guard()` on top of `SET LOCAL ROLE`. CPU was 30.6% of one core versus 20.3% for the two PostgREST processes; memory 12 MiB versus 172 → 205 MiB in total. No failures in 10 hours; first-hour to last-hour latency drift within ±3%.

# shared-rest
