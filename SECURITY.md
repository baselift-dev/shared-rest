# Security Policy

## Reporting A Vulnerability

Do not open a public issue for a suspected vulnerability or include live credentials, JWTs, tenant identifiers, database URLs, or customer data in a report.

When the public repository is created, use its private security-advisory channel. Until then, contact the repository maintainers through the existing private project channel. Include affected versions, impact, reproduction steps, and a minimal proof of concept with synthetic data.

The maintainers will acknowledge the report, validate impact, coordinate remediation, and publish an advisory when a fix is available. Response timelines depend on severity and are not guaranteed until the public maintenance policy is finalized.

## Supported Versions

The project has not made a public release. Only the current development version is evaluated for security fixes.

## Operational Security

- Use project-scoped credentials and an authoritative project registry.
- Keep `TENANT_GUARD_SQL`, PostgreSQL grants, and RLS enabled in production.
- Store JWT secrets, JWKS material, registry files, and database credentials in a secret manager or protected volume.
- Use immutable image digests and run vulnerability scans before deployment.
- Run authenticated tenant-isolation and rollback tests before expanding traffic.
