# Security Policy

## Supported Versions

Security fixes are applied to the latest minor release line on `main`.

| Version | Supported |
| --- | --- |
| `0.8.x` | Yes |
| `< 0.8` | No |

## Scope

This policy covers security vulnerabilities across:

- Control plane (`pantheond`): HTTP/HTTPS APIs, OIDC and Bearer token authentication, StreamableHTTP MCP endpoints (`/mcp`, `/mcp/codemode`), QuickJS-WASM Code Mode sandbox (`wazero`), and database/artifact storage.
- Worker sandboxes (`pantheon-worker`, `k8s-job`, and optional `openshell` drivers): pod security boundaries, RBAC, workspace isolation, and tool-cache mounts.
- Optional subscription CLI runner (`pantheon-sub-runner`): Bearer token authentication, CLI invocation isolation, and auth PVC handling.
- Helm chart (`charts/pantheon`) and CLI/TUI client (`pantheon`).

## Reporting a Vulnerability

Do not open a public GitHub issue for security vulnerabilities.

Report vulnerabilities privately through GitHub Security Advisories at:

`https://github.com/janpuc/pantheon/security/advisories/new`

Include:

- Affected component and version (for example `v0.8.3`).
- Clear reproduction steps or a minimal proof of concept.
- Expected impact and any suggested mitigation.

## Response Expectations

- Acknowledgment within 72 hours.
- Triage and remediation plan within 7 days for confirmed issues.
- Coordinated disclosure after a patched release and updated OCI digests are published.
