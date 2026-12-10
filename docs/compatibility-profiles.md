# PostgREST compatibility profiles

## Contract

- `v12` is the default and targets native `postgrest/postgrest:v12.2.3` response and planner behavior, the released version Supabase runs.
- `v15` is explicit and tracks the checked-out PostgREST v15 pre-release source and WAI suite.
- Unknown values fail startup or registry refresh. They never fall back silently.
- A project registry row can set `"compat_profile": "v12"`; otherwise it inherits `POSTGREST_COMPAT_PROFILE`.
- The profile is included in the schema-cache key, so a process can serve v15 and v12 projects without cross-profile cache reuse.

## Validation

```bash
make upstream-source-conformance
make upstream-v12-compat
make upstream-wai-conformance-full-local
```

The v12 gate saves `tmp/upstream-v12-compat-report.json`. It replays 510 extracted QuerySpec/RpcSpec cases: 506 are compared directly with native v12.2.3 and four shared-database side-effect cases run source-only to prevent the control and candidate from mutating the same counters.

The report also records v15 source expectations. Under the v12 profile, the 37 recorded v12/v15 differences are expected and are not v12 parity failures.

## Migration

The global default is `v12`, the PostgREST version Supabase ships. To move a project to v15 behavior, set `compat_profile: v15` on its registry row and validate its clients first; change the global default only after every project has moved.
