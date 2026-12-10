# Production Readiness

This document defines the evidence required to deploy shared-rest. Local conformance is necessary but does not prove a specific platform deployment is ready.

## Delivered Runtime Surface

- Multiple-project request routing with authoritative registry support and per-project compatibility profiles.
- Project-scoped JWT verification, role/audience claims, HMAC, RSA, RSA-PSS, ECDSA, Ed25519, Ed448, and JWKS inputs.
- Per-request PostgreSQL role and request-context GUCs with optional tenant guard enforcement.
- Bounded tenant pools, queues, acquisition timeouts, global concurrency, transient read retries, retry budgets, and circuit breakers.
- Per-project schema caches with TTL, bounded entries, authenticated reload, and optional PostgreSQL `LISTEN/NOTIFY` schema reload.
- PostgREST-compatible CRUD, query filters, ranges, embedding, RPC, media negotiation, OpenAPI, plan output, preferences, and error envelopes.
- Health, readiness, liveness, graceful drain, Prometheus metrics, non-root container images, and reproducible release metadata.

Detailed HTTP behavior is listed in the project [README](../README.md). Compatibility targets are defined in [compatibility profiles](compatibility-profiles.md).

## Required Runtime Contracts

A production deployment must provide:

- An authoritative project registry or an equivalently controlled project resolver.
- Project-scoped database credentials and JWT/JWKS material from a protected secret source.
- PostgreSQL roles, grants, RLS policies, and a tenant guard appropriate to the deployment.
- PgBouncer/PostgreSQL connection limits aligned with `TENANT_POOL_*` and `DB_MAX_IN_FLIGHT`.
- An explicit compatibility profile for clients that still require v12 behavior.
- Resource requests/limits, disruption budgets, topology spread, rollout health checks, observability, alerts, and rollback automation.

`AUTH_REQUIRED=false`, an empty `TENANT_GUARD_SQL`, trust authentication, and fixture secrets are local-test settings only.

## Local Gates

Run ordinary source validation:

```bash
make open-source-check
make verify
```

Run compatibility validation against a sibling PostgREST checkout:

```bash
make upstream-source-conformance
make upstream-v12-compat
make upstream-wai-conformance-full-local
```

Run a native/shared soak when changing request execution, compatibility profiles, schema planning, media handling, or authentication:

```bash
SOAK_DURATION=3h SOAK_CONCURRENCY=32 make native-shared-soak-compare
```

The latest sanitized baseline is in [reports/native-parity-2026-08-18.md](reports/native-parity-2026-08-18.md). Generated machine reports and logs remain under ignored `tmp/` paths.

## Release Candidate Gates

Build and inspect the target architecture explicitly:

```bash
PLATFORM=linux/arm64 \
EXPECTED_IMAGE_PLATFORM=linux/arm64 \
make release-candidate
```

Before publication, require:

- Source digest and OCI revision labels matching the current tree.
- Non-root runtime, expected architecture, health smoke, and immutable image digest.
- Zero accepted HIGH/CRITICAL vulnerabilities, an SBOM, and provenance/signature policy.
- A registry check that resolves the exact published digest.
- A passing local production signoff whose component gates target the intended compatibility profiles.

Publishing and platform rollout are separate approvals. The repository scripts generate plans by default and must not silently mutate a cluster.

## Platform And Live Gates

After an approved canary rollout, collect read-only evidence with explicit environment inputs:

```bash
TARGET_IMAGE=registry.example/shared-rest:tag \
EXPECTED_IMAGE_PLATFORM=linux/arm64 \
KUBE_CONTEXT=<context> \
EXPECTED_CONTEXT=<context> \
EXPECTED_GLOBAL_PROXY_IMAGE=registry.example/global-proxy:tag \
PUBLIC_STATUS_URL=https://api.example.test/platform/status \
BASE_URL=https://api.example.test/p/<project-ref>/rest/v1 \
AUTH_BEARER=<redacted> \
make production-evidence
```

Required live evidence:

- Expected image digest deployed to every intended workload.
- Deployment availability, node spread, readiness, liveness, metrics, and proxy routing.
- Authenticated CRUD/query/RPC/OpenAPI regression through the real ingress path.
- Tenant isolation with valid cross-project negative tests.
- RLS, tenant guard, PgBouncer transaction pooling, schema reload, and JWKS rotation behavior.
- Sustained load within agreed p50/p95/p99, error-rate, saturation, and database connection budgets.
- Process restart, database failover, dependency outage, graceful drain, rollback, and recovery tests.

## Completion Rule

`make production-audit` intentionally fails until release, security, registry, platform, live regression, live load, and signoff evidence refer to the same source and image.

Do not call the product a fleet-wide drop-in replacement solely because local PostgREST data-plane suites pass. A controlled canary is justified only after local gates pass; broad production replacement additionally requires all live gates and an exercised rollback path.
