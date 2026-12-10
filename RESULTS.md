# Verification Results

The current public-safe compatibility baseline is documented in [Native PostgREST parity baseline](docs/reports/native-parity-2026-08-18.md).

Summary:

- Upstream v15 WAI: 1,316 examples, 0 failures, 1 upstream-pending example
- Explicit native v12 corpus: 510/510 passed
- Three-hour native v12 comparison: 2,389,018/2,389,018 response pairs passed with zero unexpected differences
- JWT long-run comparison: 895,878 valid/tampered response pairs across RSA, RSA-PSS, ECDSA, Ed25519, and Ed448

Generated logs, machine reports, build caches, and environment-specific production evidence belong under the ignored `tmp/` directory. They must be regenerated from the current source and reviewed for sensitive data before external publication.
