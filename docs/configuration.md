# Configuration Schema

Pantheon separates cluster configuration (Helm values rendered to `/etc/pantheon/config.yaml`) from user client configuration (`~/.config/pantheon/config.toml`).

## Helm Chart Values (`charts/pantheon/values.yaml`)

Deploy Pantheon from the OCI chart registry:

```bash
helm install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --namespace ai \
  --create-namespace \
  -f values.yaml
```

### Core Sections

| Path | Default | Purpose |
| --- | --- | --- |
| `database.driver` | `sqlite` | Storage engine (`sqlite` or `postgres` with `pgvector` and `tsvector`) |
| `database.dsnSecretRef` | `""` | Kubernetes Secret containing PostgreSQL connection URI |
| `persistence.enabled` | `true` | Persistent volume for SQLite database and artifact storage |
| `restate.enabled` | `true` | Embedded Restate server for durable workflows and human gates |
| `worker.driver` | `k8s-job` | Worker isolation backend (`k8s-job`, `openshell`, or `local`) |
| `worker.toolCache.enabled` | `false` | Optional shared PVC for `mise` tool caches across runs |
| `gateway.llmUrl` | `""` | OpenAI-compatible gateway URL (for example `agentgateway`) |
| `gateway.mcpBaseUrl` | `""` | Upstream MCP gateway URL for sandboxed Code Mode calls |
| `gateway.mcpRoutes` | `[]` | Exposed MCP server route names discoverable by agents |
| `auth.mode` | `token` | Control plane auth (`token`, `oidc`, or `none` for local dev) |
| `notifications.publicUrl` | `""` | Public HTTPS origin for Web Push payloads and links |
| `httpRoute.enabled` | `false` | Gateway API `HTTPRoute` integration |
| `serviceMonitor.enabled` | `false` | Prometheus `ServiceMonitor` scraping `/metrics` |

## Declarative 5-Role Routing (`roles`)

The chart renders `values.roles` into a ConfigMap mounted at `/etc/pantheon/config.yaml` (`PANTHEON_CONFIG`) with a `checksum/config` rollout annotation so GitOps changes apply cleanly on every deploy.

```yaml
roles:
  chat:
    primary: sub/agy/gemini-4-neon
    fallbacks: []
  code:
    primary: sub/agy/gemini-4-neon
    fallbacks:
      - sub/codex/gpt-6.3-astra
      - sub/claude/claude-sonnet-5-5
  fast:
    primary: sub/google-ai-ultra/gemini-3.5-flash-lite
    fallbacks: []
  deep:
    primary: sub/claude/claude-opus-5-5
    fallbacks: []
  review:
    enabled: false
    primary: sub/claude/claude-sonnet-5-5
    fallbacks: []
  microTask: local/qwen3-1.7b
```

Role semantics:

- `chat`: Strictly pinned foreground voice. Never silently swapped when quota drops.
- `code`: Quota-aware builder. Fails over across configured models when a pool reaches 90% used.
- `fast`: Background Sparks, parallel sub-queries, titles, and memory compaction.
- `deep`: Explicit `/deep` turns or automatic Loop-Breaker strike-2 escalation.
- `review`: Strictly opt-in cross-family blocker audit (off by default).
- `microTask`: Optional low-latency local model used by inline ghost-text autocomplete (`POST /api/v1/stream/suggest`) with zero cloud quota burn.

## Client XDG Configuration (`~/.config/pantheon/config.toml`)

Run `pantheon init` to generate `~/.config/pantheon/config.toml` with `0600` permissions:

```toml
server_url = "https://pantheon.example.com"
token = "your-api-token"
theme = "dark"
default_profile = "prod"

[profiles.prod]
server_url = "https://pantheon.example.com"
token = "your-api-token"
theme = "dark"

[keybindings]
palette = "ctrl+k"
help = "ctrl+/"
usage = "ctrl+u"
toggle_tools = "ctrl+o"
fork_mode = "alt+f"
view_stream = "alt+1"
view_inbox = "alt+2"
view_projects = "alt+3"
undo = "alt+z"
retry = "alt+r"
```

Environment variables (`PANTHEON_URL`, `PANTHEON_TOKEN`, `PANTHEON_THEME`, `PANTHEON_PROFILE`) override file values for scripts and CI.
