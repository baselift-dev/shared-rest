# Changelog

All notable changes will be documented in this file. The format follows Keep a Changelog, and public releases will use semantic versioning.

## Unreleased

### Added

- Multiple-project-aware Supabase REST routing and tenant isolation controls.
- PostgREST v15 default behavior and explicit v12 compatibility profile.
- CRUD, relationship embedding, RPC, media negotiation, OpenAPI, plan output, schema reload, and upstream-compatible error handling.
- JWT verification for HMAC, RSA, RSA-PSS, ECDSA, Ed25519, and Ed448 keys.
- Local release, conformance, load, soak, security, and production evidence tooling.

### Changed

- Development and production scripts now use portable paths and explicit platform endpoints.
- Public documentation no longer embeds private environment identifiers or historical internal deployment details.

### Security

- Runtime images use a non-root distroless user.
- Project registry, pool limits, retry budgets, and tenant guards fail closed under invalid or overloaded conditions.
