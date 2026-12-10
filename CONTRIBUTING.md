# Contributing

Thanks for helping improve shared-rest. The project is being prepared for a public release; the repository owner must select a license before external contributions can be accepted and redistributed.

## Development Setup

Required tools:

- Go 1.25 or newer
- Docker
- PostgreSQL client tools for fixture tests
- A sibling PostgREST checkout at `../postgrest`, or `POSTGREST_SOURCE_DIR` pointing to one, for upstream conformance

Start with:

```bash
go mod download
make test
make race
make vet
```

## Change Guidelines

- Keep changes scoped and preserve the existing package boundaries.
- Add focused tests for behavior changes and regressions.
- Treat v15 as the default compatibility profile and v12 as an explicit migration profile.
- Do not add credentials, tenant data, internal hostnames, cloud account IDs, cluster identifiers, or generated files.
- Do not commit files from `bin/`, `tmp/`, local environment files, or Haskell/Cabal build caches.
- Keep external platform and Kubernetes changes outside this repository.

## Validation

For ordinary changes:

```bash
make open-source-check
make verify
```

For PostgREST behavior changes:

```bash
make upstream-source-conformance
make upstream-v12-compat
make upstream-wai-conformance-full-local
```

Docker-based suites create local disposable containers. They must leave unrelated containers and external infrastructure untouched.

## Pull Requests

Describe the behavior change, compatibility profile impact, tests run, and any remaining limitation. Security issues must follow [SECURITY.md](SECURITY.md) and should not be opened publicly before coordinated disclosure.
