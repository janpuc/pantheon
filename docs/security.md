# Security and Operations

Pantheon is built for self-hosted operation on private infrastructure with zero external telemetry. Every execution boundary (authentication, inline Code Mode scripting, background worker pods, PR shipping, and supply-chain verification) is enforced deterministically in code.

## Threat Model and Trust Boundaries

Pantheon separates untrusted or semi-trusted model outputs from cluster secrets and host resources across four layers:

1. **Ingress and API boundary**: all HTTP API, SSE, artifact download, and `/preview/{run_id}/` endpoints require authentication (`token` or `oidc`) unless explicitly set to `auth.mode=none` for local loopback development.
2. **Inline script boundary**: model-generated JavaScript inside `execute_code` runs in an embedded `wazero` QuickJS-WASM sandbox capped at `64 MiB` linear memory with zero host filesystem access, zero shell execution, and SSRF protection on `pantheon.webFetch`.
3. **Worker execution boundary**: background coding runs execute inside ephemeral non-root Kubernetes Jobs (`uid=1000`), never inside the `pantheond` control plane pod.
4. **Repository delivery boundary**: workers never push directly to protected branches. Code enters your repository only after passing deterministic checks, deterministic secret scanning, and explicit human approval.

---

## Authentication Modes

### Bearer Token (`auth.mode=token`)

The default mode for single-operator clusters and CLI automation:

- Supply a high-entropy token via `auth.tokenSecretRef` (`PANTHEON_AUTH_TOKEN`).
- The CLI sends `Authorization: Bearer <token>` on every API request and SSE stream.
- The browser PWA accepts the token at sign-in and stores an HttpOnly session cookie or local bearer token.

### OpenID Connect (`auth.mode=oidc`)

Integrate Pantheon directly with an OIDC identity provider such as Pocket-ID, Authelia, Authentik, or Keycloak behind Envoy Gateway or Ingress:

```yaml
auth:
  mode: oidc
  oidc:
    issuerUrl: https://id.example.com
    redirectUrl: https://pantheon.example.com/api/v1/auth/callback
    credentialsSecretRef:
      name: pantheon-oidc
      clientIdKey: OIDC_CLIENT_ID
      clientSecretKey: OIDC_CLIENT_SECRET
```

OIDC sessions use signed, `HttpOnly`, `Secure`, `SameSite=Lax` cookies. You can combine browser OIDC sign-in with bearer token auth for headless CLI/API clients.

---

## QuickJS-WASM Sandbox Isolation

Every `execute_code` tool call instantiates a fresh `wazero` WebAssembly module running QuickJS:

- **Memory cap**: strictly limited to `64 MiB` per execution so runaway allocations terminate cleanly without impacting `pantheond`.
- **No direct OS access**: the WASM guest has no filesystem mounts, no environment variables, no raw TCP sockets, and no child process syscalls.
- **Allowlisted MCP routes**: `mcp.call(server, tool, args)` rejects any server not explicitly listed in `gateway.mcpRoutes`.
- **SSRF protection**: `pantheon.webFetch` resolves DNS before connecting and blocks loopback (`127.0.0.0/8`, `::1`), RFC 1918 private networks, link-local metadata ranges (`169.254.0.0/16`), and `.svc.cluster.local` internal endpoints.

---

## Hardened Non-Root Worker Jobs

Each `k8s-job` worker pod created by `RunWorkflow` enforces strict Kubernetes Pod Security Standards:

```yaml
securityContext:
  runAsNonRoot: true
  runAsUser: 1000
  runAsGroup: 1000
  fsGroup: 1000
  seccompProfile:
    type: RuntimeDefault
containers:
  - name: worker
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop: ["ALL"]
```

- **Ephemeral workspaces**: source checkouts live on `emptyDir` volumes destroyed when the Job finishes.
- **No cluster credentials**: worker Jobs do not mount a Kubernetes API token (`automountServiceAccountToken: false`) and never receive your `PANTHEON_GITHUB_TOKEN` or database credentials. Git push and PR creation happen solely inside `pantheond` after your explicit Approve and Ship decision.

---

## Pre-PR Deterministic Secret Scanning

Before `pantheond` pushes any worker-generated branch to GitHub, `internal/gitship/` runs a deterministic scanner over every added diff line, blocking patterns including:

- PEM private key headers (`BEGIN RSA PRIVATE KEY`, `BEGIN OPENSSH PRIVATE KEY`, `BEGIN EC PRIVATE KEY`)
- Cloud provider keys (AWS access keys, GCP service account JSON keys)
- GitHub PATs (`ghp_`, `github_pat_`, `gho_`), OpenAI/Anthropic/Slack/Stripe API tokens
- Embedded URI credentials (`postgres://user:pass@`, `https://token@`)

If any secret pattern matches, the push is refused with an explicit error naming the offending file and line so nothing sensitive ever leaves your cluster.

---

## SLSA v1 Build Provenance Verification

Every release of `pantheon` publishes GitHub Artifact Build Provenance attestations for all four CLI archives (`darwin/arm64`, `darwin/amd64`, `linux/arm64`, `linux/amd64`) and all three multi-arch container images (`ghcr.io/janpuc/pantheon`, `ghcr.io/janpuc/pantheon-worker`, `ghcr.io/janpuc/pantheon-sub-runner`).

Verify a downloaded CLI binary or archive before running it:

```bash
gh attestation verify pantheon_v1.13.0_linux_amd64.tar.gz --repo janpuc/pantheon
```

Verify a container image digest:

```bash
gh attestation verify oci://ghcr.io/janpuc/pantheon:v1.13.0 --repo janpuc/pantheon
```

---

## Backup Strategy (PostgreSQL and PVCs)

Pantheon's persistent state lives in three places:

1. **PostgreSQL database**: projects, Brain claims and vectors, runs, Step Rails, Inbox cards, policies, usage ledger, and auto-generated VAPID keys. Back up continuously with CloudNativePG scheduled backups or `pg_dump`.
2. **`pantheon-data` PVC (`/data`)**: uploaded artifacts, verified worker bundles, and global `/data/skills`. Snapshot periodically (for example with Kopiur or VolSync running as `uid=1000`).
3. **`pantheon-sub-runner` PVC (`/home/pantheon`)**: optional subscription CLI OAuth credentials. Back up with PVC snapshots or re-run `pantheon-login.sh` on recovery.

The Restate PVC holds active workflow journals and in-flight Human Gate awakeables. Snapshot it alongside PostgreSQL or drain active runs before restoring.

---

## Troubleshooting Matrix (`pantheon doctor`)

| Doctor Check | Symptom | Resolution |
| --- | --- | --- |
| `healthz` FAIL | Connection refused or TLS error | Verify `url` in `pantheon config show`, DNS/HTTPRoute, and `kubectl -n <ns> get pods` |
| `auth/status` 401 | Unauthorized token | Refresh token in `config.toml` or verify `token_cmd` output matches `auth.tokenSecretRef` |
| `restate=false` | Runs stay queued or fail to register | Check `pantheon-restate` pod logs, confirm `publishNotReadyAddresses: true` on the Restate Service, and verify port `9080` reachability |
| `sub-runner` unreachable | `sub/...` models return 502 | Confirm `deploy/pantheon-sub-runner` is `1/1 Running` and `subscriptionRunner.tokenSecretRef` matches |
| `quota-probes` stale | One pool shows `stale` or `parse_error` | Run `pantheon api models refresh`. If one provider CLI changed format, other pools and chat remain unaffected |
| `web-push` disabled | No notifications on iPhone | Set `notifications.publicUrl` and `notifications.webPush.subject` in `values.yaml`, then launch Pantheon from the iOS Home Screen icon |

## Responsible Vulnerability Reporting

Report security vulnerabilities privately via GitHub Security Advisories at `https://github.com/janpuc/pantheon/security/advisories/new`. Do not open public issues for undisclosed vulnerabilities. See `SECURITY.md` in the repository root for scope and response timelines.

---

## Backup and Restore Walkthrough

### Logical PostgreSQL Dump and Restore

Create a consistent logical snapshot of the Pantheon database anytime:

```bash
kubectl -n ai exec deploy/pantheon-postgres-1 -- \
  pg_dump -U pantheon -Fc pantheon > pantheon-backup.dump
```

Restore into a fresh PostgreSQL instance (ensure the `vector` extension is enabled before restoring):

```bash
psql "$PANTHEON_DB_DSN" -c "CREATE EXTENSION IF NOT EXISTS vector;"
pg_restore --clean --if-exists -d "$PANTHEON_DB_DSN" pantheon-backup.dump
```

### PVC Snapshot Checklist

When snapshotting `pantheon-data` (`/data`) and `pantheon-sub-runner` (`/home/pantheon`) with Kopiur, VolSync, or Velero:

- Run backup jobs with `runAsUser: 1000` and `fsGroup: 1000` to match container file ownership cleanly.
- Verify the latest snapshot completed successfully before pruning old backups.
- Keep backup encryption keys in an external secret store separate from the cluster.

## Production Hardening Checklist

Before exposing your Pantheon instance outside your local network:

1. Confirm `auth.mode` is `token` or `oidc` (never `none`).
2. Confirm TLS is terminated cleanly at your Ingress or Gateway API `HTTPRoute` with valid HTTPS certificates (required for iOS Web Push and secure OIDC cookies).
3. Restrict `gateway.mcpRoutes` strictly to the specific MCP servers you intend models to query.
4. Keep port `9080` (Restate internal service) and `pantheon-sub-runner` port `8090` strictly `ClusterIP` with zero external routes.
5. Verify downloaded CLI archives and container digests with `gh attestation verify` against `janpuc/pantheon`.
