# Native PostgREST Parity Baseline

Date: 2026-08-18 UTC

## Scope

- Candidate: shared-rest with the explicit v12 compatibility profile
- Control: `postgrest/postgrest:v12.2.3`
- Database: disposable local PostgreSQL 16 fixture
- Duration: 10,800 seconds
- Concurrency: 32 paired workers
- Source digest: `c52a29fea5646d048ad6f72ed11741129464510ea12d6500cdebf7101b423600`

## Compatibility

- Functional preflight: 54/54 passed
- Repeated comparisons: 2,389,018/2,389,018 passed
- Unexpected status/body/key-header differences: 0
- v12 extracted corpus: 510/510 passed
- Upstream v15 WAI: 1,316 examples, 0 failures, 1 upstream-pending CSV insert example
- JWT long-run comparisons: 895,878 valid/tampered pairs across RS256, ES256/384/512, Ed25519, Ed448, and PS256/384/512

The repeated set covered relation reads, filters, order, ranges, counts, embeds, computed relationships, FTS, aggregates, JSON paths, CSV, singular and null-stripped media, RPC, plan output, OpenAPI v12 metadata, and JWT acceptance/rejection.

## Stability And Performance

No candidate/control/database container restarted or was OOM-killed. shared-rest memory samples stayed around 8.9-10.5 MiB without sustained growth.

| Service | p50 | p95 | p99 | max |
| --- | ---: | ---: | ---: | ---: |
| shared-rest | 7.6 ms | 50.5 ms | 81.1 ms | 4.8002 s |
| native v12.2.3 | 94.5 ms | 345.1 ms | 597.6 ms | 4.9207 s |

This is a compatibility soak, not an isolated capacity benchmark. Both services shared one PostgreSQL instance, each worker called shared-rest before native, and asymmetric JWT cases formed a substantial part of the workload. The figures demonstrate no observed candidate regression under this workload; they must not be used directly for production sizing.

## Conclusion

The tested REST data-plane surface supports a controlled project canary. Fleet-wide production replacement still requires a release image built from the current source, vulnerability and provenance evidence, real tenant/RLS/PgBouncer regression, platform readiness, live load, rollback, and failover validation.

Raw generated reports remain local build artifacts under the ignored `tmp/` directory and are not part of the publishable source tree.
