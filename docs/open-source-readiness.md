# Open-source Readiness

## Current Status

The current source tree is organized for a future public release, but it is not yet approved for publication or redistribution.

Completed repository hygiene:

- Generated binaries, temporary reports, Haskell/Cabal caches, environment files, and editor files are ignored.
- Upstream PostgREST tests use a portable sibling-checkout default.
- Platform endpoints and credentials must be supplied explicitly.
- Public-safe contribution, security, changelog, production-readiness, and test-result documents are present.
- `make open-source-check` validates source hygiene, formatting, module integrity, unit tests, race tests, vet, and optional Trivy scanning.

## Blocking Decisions

1. Select and approve an open-source license. No `LICENSE` file is intentionally provided yet.
2. Confirm the public module path and OCI source URL. The current value is `github.com/verdent/shared-rest`.
3. Decide the public governance model, maintainer list, code of conduct, support policy, and release cadence.
4. Create a Git repository and audit all history before publishing. This directory currently has no Git metadata, so current-tree checks cannot prove history safety.
5. Establish public CI, dependency update automation, signed release artifacts, SBOM generation, and provenance attestations.

## Publication Checklist

```bash
REQUIRE_LICENSE=true RUN_TRIVY=true make open-source-check
make verify
make upstream-source-conformance
make upstream-v12-compat
make upstream-wai-conformance-full-local
```

Before the first public push:

- Review the complete Git history with a secret scanner; checking only the current tree is insufficient.
- Prefer a clean public snapshot if private history contains environment files, credentials, internal endpoints, or generated evidence.
- Verify third-party dependency and fixture licensing, especially the copied/generated upstream PostgREST test harness.
- Build from a clean checkout and publish checksums, SBOM, vulnerability results, and the exact source revision.
- Do not publish files under `tmp/` or any production evidence containing tenant or infrastructure identifiers.
