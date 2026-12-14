# Security Model

Pantheon is designed for self-hosted, single-operator Kubernetes clusters where autonomous workers execute untrusted code and access external tools.

## Isolation Layers

1. **Control Plane Authentication**: Every `/api/v1/*` endpoint (including `/api/v1/openapi.json` and `/mcp`) requires either an OIDC session cookie or a Bearer token (`auth.mode: token` or `auth.mode: oidc`). Only `/healthz`, `/readyz`, and static sign-in assets are unauthenticated.
2. **QuickJS-WASM Code Mode Sandbox**: Inline scripts executed by agents run inside a fresh `wazero` QuickJS-WASM isolate (`github.com/fastschema/qjs`) with a 64 MiB memory ceiling, strict wall-clock timeout, and zero direct host filesystem or raw network access. External tools are reachable exclusively through controlled host bridge functions (`mcp.*`, `artifacts.*`, `pantheon.*`).
3. **Hardened Kubernetes Worker Jobs**: Worker sandboxes (`worker.driver: k8s-job`) run as non-root containers with `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, dropped Linux capabilities, and ephemeral `emptyDir` workspaces. When a shared `toolCachePvc` is enabled on ReadWriteOnce storage, worker pods automatically co-locate via pod affinity to prevent Multi-Attach deadlocks.
4. **Pre-PR Secret Scanning**: Before `inbox.ship` opens a GitHub pull request, Pantheon scans modified files for high-entropy credentials, private keys, and provider tokens, blocking shipment if a secret is detected.
5. **Sandboxed Preview Proxy**: Static previews served under `/preview/<run-id>/` emit strict `Content-Security-Policy` headers isolating previewed output from the control plane origin.
6. **Build Provenance**: Every GitHub Release publishes SHA-256 checksums and SLSA Build Provenance attestations (`actions/attest-build-provenance`) for all multi-arch CLI binaries, `.tar.gz` archives, and container images.

## Reporting Vulnerabilities

Do not open public GitHub issues for security bugs. Report vulnerabilities privately via GitHub Security Advisories:

`https://github.com/janpuc/pantheon/security/advisories/new`

Include the affected component and version, minimal reproduction steps, and expected impact. Maintainers aim to acknowledge reports within 72 hours and provide a remediation plan within 7 days.
