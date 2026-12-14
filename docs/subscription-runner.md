# Subscription Runner

Many engineers already pay for flat-rate AI subscriptions (Claude Pro/Max, ChatGPT Plus/Pro via Codex, or Google AI Ultra via `agy` and `pi`). Instead of paying double on metered API bills, Pantheon provides an optional, isolated **Subscription Runner** deployment (`pantheon-sub-runner`) that executes those official CLIs under your existing subscriptions while keeping full Universal 2-Tool Code Mode parity.

## Architecture and Isolation

`pantheon-sub-runner` runs as a separate Kubernetes Deployment inside the same namespace as `pantheond`:

- **Non-root execution**: runs as `uid=1000` (`pantheon`) with a persistent `1Gi` PVC mounted at `/home/pantheon` so OAuth sessions and CLI tokens persist across pod restarts and upgrades.
- **Internal-only HTTP API**: listens on ClusterIP port `8090` (never exposed publicly) and authenticates every request from `pantheond` using a shared bearer token (`subscriptionRunner.tokenSecretRef`).
- **Preinstalled official CLIs**: ships with `pi`, `claude`, and `codex` (and supports optional `agy` installed on the persistent PVC under `/home/pantheon/.local/bin/agy`).
- **MCP Code Mode parity**: `pantheon-sub-runner` configures each CLI's native MCP bridge (`mcp.json` for `pi`, `--mcp-config` for `claude`, MCP server config for `codex`, and `mcpServers` for `agy acp`) pointing back to `pantheond`'s internal Code Mode MCP endpoint so subscription models get the exact same `discover_apis` and `execute_code` tools as gateway API models.

---

## Deploying `pantheon-sub-runner`

Enable the sidecar in `values.yaml` and declare the `sub/<provider>/<model>` identifiers you want exposed to Pantheon's router:

```yaml
subscriptionRunner:
  enabled: true
  models:
    - sub/agy/gemini-pro
    - sub/claude/claude-sonnet
    - sub/claude/claude-opus
    - sub/codex/gpt-5-codex
    - sub/google-ai-ultra/gemini-flash
  tokenSecretRef:
    name: pantheon-sub-runner-token
    key: token
  persistence:
    enabled: true
    size: 1Gi
  resources:
    requests:
      cpu: 50m
      memory: 192Mi
    limits:
      memory: 1Gi
```

Apply the Helm upgrade and confirm the pod is Running:

```bash
kubectl -n ai rollout status deploy/pantheon-sub-runner
```

---

## Interactive One-Time CLI Authentication

Because subscription CLIs use browser or device-code OAuth flows, you authenticate each CLI once interactively inside the running `pantheon-sub-runner` pod. Credentials are stored on the persistent `1Gi` PVC and survive all future upgrades.

Run the helper script inside the pod:

```bash
# Claude Code
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login.sh claude

# Codex CLI
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login.sh codex

# Pi CLI
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login.sh pi

# Antigravity CLI (if installed at /home/pantheon/.local/bin/agy)
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login.sh agy
```

Check authentication status across all four CLIs from your terminal or the PWA **Quotas** drawer:

```bash
pantheon doctor
pantheon api status get
```

A healthy authenticated deployment reports:

```text
  [  OK] sub-runner     reachable=true authenticated=4/4
```

---

## Fault-Isolated, Drift-Tolerant Quota Probes

Subscription CLIs do not share a standardized quota API, and their output formats evolve frequently. Pantheon isolates every provider probe inside `internal/usage/` and `pantheon-sub-runner` (`GET /v1/usage`) with strict failure isolation:

- **Per-provider parsers**: each provider (`agy`, `claude`, `codex`, `minimax`, `opencode`) parses its native multi-window usage format (5-hour rolling windows, 7-day rolling windows, and model-scoped pools) into one normalized JSON schema.
- **Schema-drift resilience**: if a CLI changes its output format or times out, only that single pool transitions to `stale` or `parse_error`. Pantheon preserves the last known good windows, logs the parse diagnostic, and **never** blocks chat, worker dispatch, or other pools.
- **Background refresh + manual probe**: probes refresh every `quotaProbes.refreshMinutes` (default `5` minutes) and can be triggered immediately via `pantheon api models refresh` or the **Refresh** button in the PWA Quotas drawer.

### Prometheus Quota Metrics

When `serviceMonitor.enabled=true`, `pantheond` exports live pool health and remaining percentages to Prometheus for alerting and Grafana dashboards:

| Metric | Labels | Description |
| --- | --- | --- |
| `pantheon_tank_remaining_pct` | `pool`, `window`, `model_scope` | Remaining quota percentage (`0` to `100`) |
| `pantheon_tank_reset_timestamp_seconds` | `pool`, `window`, `model_scope` | Unix timestamp of next quota window reset |
| `pantheon_quota_probe_ok` | `pool` | `1` when latest probe succeeded, `0` on error or stale |

---

## Troubleshooting Auth Expiration

If an OAuth refresh token expires or a provider forces re-authentication:

1. **Check status**: run `pantheon doctor` or inspect the **Quotas & Workers** drawer in the PWA. Any unauthenticated CLI displays a `login needed` badge along with a copyable `kubectl exec` command.
2. **Re-authenticate in place**: run `kubectl -n <namespace> exec -it deploy/pantheon-sub-runner -- pantheon-login.sh <cli>` without restarting the pod or wiping the PVC.
3. **Refresh probes**: run `pantheon api models refresh` to clear any `stale` or `limited_until` state immediately.
4. **Verify PVC ownership**: if a storage migration changed volume permissions, confirm `/home/pantheon` is owned by `uid=1000:1000` (`kubectl -n <namespace> exec deploy/pantheon-sub-runner -- ls -ld /home/pantheon`).

---

## How Each CLI Adapter Executes Under the Hood

`pantheon-sub-runner` wraps each official CLI in a dedicated adapter (`internal/engine/`) so Pantheon receives uniform streaming text, usage tokens, and Universal 2-Tool Code Mode support across all four providers:

| Provider Prefix | CLI Binary | Transport | Code Mode MCP Wiring |
| --- | --- | --- | --- |
| `sub/agy/<model>` | `agy` | ACP JSON-RPC (`agy acp`) | Passes `mcpServers` with Pantheon internal MCP endpoint and auto-approves Code Mode calls while rejecting direct host FS/terminal calls |
| `sub/claude/<model>` | `claude` | Print/stream JSON (`claude -p`) | Temporary `--mcp-config` JSON pointing to Pantheon internal MCP endpoint |
| `sub/codex/<model>` | `codex` | Exec JSON (`codex exec`) | Scoped MCP config pointing to Pantheon internal MCP endpoint |
| `sub/google-ai-ultra/<model>` | `pi` | RPC mode (`pi --mode rpc`) | Temporary `--agent-dir` with symlinked auth/settings and generated `mcp.json` |

## Inspecting Live Usage Probes Directly

To verify how `pantheon-sub-runner` reports normalized usage windows inside the cluster, query `pantheon api models quotas` or inspect the runner health endpoint from inside the namespace:

```bash
# View normalized pool snapshots via Pantheon control plane
pantheon api models quotas

# Check subscription runner pod logs for probe diagnostics
kubectl -n ai logs deploy/pantheon-sub-runner --tail=100
```

## Upgrading Without Re-Authenticating

Because `pantheon-sub-runner` mounts its `1Gi` PVC at `/home/pantheon`, upgrading the container image or recreating the pod preserves all CLI login tokens (`~/.claude`, `~/.codex`, `~/.pi`, `~/.antigravity`, and optional `/home/pantheon/.local/bin/agy`). You can also pin `subscriptionRunner.image.tag` independently in `values.yaml` so routine `pantheond` upgrades do not restart the subscription sidecar unnecessarily.
