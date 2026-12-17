# Configuration Schema

Pantheon separates server configuration (declarative YAML rendered from Helm values plus 12-factor secret environment overrides) from client configuration (standard XDG `config.toml` with named profiles and remappable keybindings). Zero personal model IDs, endpoints, or namespaces are hardcoded in the binary.

## Configuration Precedence

### Server (`pantheond`)

When resolving model routing and runtime settings, `pantheond` applies the following precedence from highest to lowest:

| Priority | Source | Use Case |
| --- | --- | --- |
| 1 (highest) | Runtime database overrides (via PWA Policy drawer or `POST /api/v1/policy`) | Temporary live adjustments or per-project overrides without redeploying |
| 2 | Explicit environment variables (`PANTHEON_*`) | Kubernetes Secret injection, 12-factor overrides, local dev |
| 3 | Declarative YAML file (`/etc/pantheon/config.yaml` via `PANTHEON_CONFIG`) | GitOps-managed Helm ConfigMap (`roles`, `brain`, `gateway`) |
| 4 (lowest) | Dynamic discovery defaults | First discovered gateway or subscription model when unset |

### Client (`pantheon` CLI and TUI)

| Priority | Source | Example |
| --- | --- | --- |
| 1 (highest) | CLI flags | `--url`, `--token`, `--profile`, `--config` |
| 2 | Environment variables | `PANTHEON_URL`, `PANTHEON_TOKEN`, `PANTHEON_PROFILE`, `PANTHEON_CONFIG` |
| 3 | XDG config file | `$XDG_CONFIG_HOME/pantheon/config.toml` (default `~/.config/pantheon/config.toml`) |
| 4 (lowest) | Built-in defaults | `http://127.0.0.1:8080`, default keybindings |

---

## Helm Chart `values.yaml` Reference

Every value in `charts/pantheon/values.yaml` is validated automatically against `charts/pantheon/values.schema.json` (JSON Schema draft-07) during `helm lint`, `helm template`, and `helm upgrade`.

```yaml
image:
  repository: ghcr.io/janpuc/pantheon
  tag: ""                         # Defaults to Chart appVersion
  pullPolicy: IfNotPresent

replicaCount: 1

database:
  driver: postgres                # sqlite | postgres
  sqlitePath: /data/pantheon.db   # Used when driver=sqlite
  dsnSecretRef:
    name: pantheon-postgres-app   # Required when driver=postgres
    key: uri

persistence:
  enabled: true                   # Stores /data/artifacts and local skills
  storageClass: ""
  size: 2Gi

restate:
  enabled: true                   # Deploys in-cluster Restate StatefulSet
  externalIngressUrl: ""          # Optional external Restate ingress
  externalAdminUrl: ""            # Optional external Restate admin
  image:
    repository: docker.io/restatedev/restate
    tag: "1.8.1"
  persistence:
    enabled: true
    storageClass: ""
    size: 1Gi
  resources:
    requests: { cpu: 25m, memory: 128Mi }
    limits: { memory: 512Mi }

worker:
  mode: auto                      # auto | agent | bundle
  driver: k8s-job                 # k8s-job | agent-sandbox | local
  image: ghcr.io/janpuc/pantheon-worker:v1.36.2
  maxConcurrentRuns: 4
  imageVolumes: []                # Optional Kubernetes ImageVolume toolchains at /opt/tc/<name>
  landlock: true                  # Pure-Go Linux Landlock LSM worker confinement
  toolCachePvc: ""                # Existing PVC name, or use toolCache below
  toolCache:
    enabled: true                 # Provisions shared mise tool cache PVC
    storageClass: ""
    size: 5Gi

sandboxWarmPool:
  enabled: false                  # agent-sandbox SandboxWarmPool claims, roughly 0.3 to 0.9 seconds
  name: ""
  templateName: ""
  replicas: 1

buildkit:
  enabled: false                  # Optional shared rootless BuildKit cache service
  port: 1234
  cacheSizeLimit: "2Gi"

tetragon:
  enabled: false                  # Optional Cilium Tetragon kernel X-Ray ingestion
  endpoint: ""
  logPath: ""

ssh:
  enabled: false                  # Embedded Wish SSH TUI + native Git origin
  port: 2222
  serviceType: ClusterIP
  hostKeyPath: /data/ssh_host_ed25519_key
  authorizedKeysSecretRef:
    name: ""
    key: authorized_keys

subscriptionRunner:
  enabled: false                  # Optional non-root CLI sidecar deployment
  models: []                      # Exposed sub/<provider>/<model> IDs
  tokenSecretRef:
    name: ""
    key: token
  persistence:
    enabled: true
    size: 1Gi

gateway:
  llmUrl: ""                      # OpenAI-compatible /v1 endpoint
  mcpBaseUrl: ""                  # Optional MCP proxy base URL
  mcpRoutes: []                   # Allowed MCP route names (default empty)
  defaultModel: ""                # Default foreground model ID
  models: []                      # String IDs or { id, costTier, pool, inputCostPerM, outputCostPerM }
  apiKeySecretRef:
    name: ""
    key: token

roles:
  chat:
    primary: ""                   # Tier 1: strictly pinned foreground voice
    fallbacks: []
  code:
    primary: ""                   # Tier 1: primary background build model
    fallbacks: []                 # Failover chain when pool >= 90% used
  review:
    enabled: false                # Tier 1: opt-in independent cross-family audit
    primary: ""
    fallbacks: []
  fast:
    primary: ""                   # Tier 2: Sparks, RLM llm.map, titles, distillation
    fallbacks: []
  microTask: ""                   # Tier 3: local or tiny model for ghost text and slugs
  microTaskFallback: ""
  deep:
    primary: ""                   # Tier 0 Frontier: strictly request-only (/deep), never auto-routed
    fallbacks: []

brain:
  embedUrl: ""                    # OpenAI-compatible /v1/embeddings endpoint
  embedModel: ""                  # Embedding model ID (e.g. bge-embedding-m3)
  rerankUrl: ""                   # Cross-encoder /v1/rerank endpoint
  rerankModel: ""                 # Reranker model ID (e.g. bge-reranker-v2-m3)

auth:
  mode: token                     # none | token | oidc
  tokenSecretRef:
    name: ""
    key: token
  oidc:
    issuerUrl: ""
    redirectUrl: ""
    credentialsSecretRef:
      name: ""
      clientIdKey: OIDC_CLIENT_ID
      clientSecretKey: OIDC_CLIENT_SECRET

notifications:
  publicUrl: ""                   # Public HTTPS URL for push click links
  webPush:
    subject: ""                   # VAPID subject (https://example.com or mailto:ops@example.com)
  pushover:
    enabled: false
    tokenSecretRef: { name: "", key: token }
    userSecretRef: { name: "", key: user }

git:
  provider: github                # Optional remote mirror forge: github | gitea | forgejo
  host: ""
  apiBase: ""
  tokenSecretRef:
    name: ""                      # Optional PAT for remote mirror push
    key: token

quotaProbes:
  refreshMinutes: 5
  minimaxApiKeySecretRef: { name: "", key: Authorization }
  opencodeApiKeySecretRef: { name: "", key: Authorization }

httpRoute:
  enabled: false                  # Gateway API HTTPRoute
  annotations: {}
  parentRefs: []
  hostnames: []

serviceMonitor:
  enabled: false                  # Prometheus Operator ServiceMonitor for pantheond and sub-runner
  interval: 30s

grafanaDashboard:
  enabled: false                  # Built-in Pantheon AI Workspace ConfigMap + GrafanaDashboard CRD
  allowCrossNamespaceImport: true
  instanceSelector:
    dashboards: grafana
  prometheusDatasource: prometheus

telemetry:
  otlpEndpoint: ""                # Optional OTLP HTTP/gRPC trace collector (OTEL_EXPORTER_OTLP_ENDPOINT)
  traceRetentionDays: 7           # Local SQL trace retention in days (default 7)

fabric:
  blobsDir: "/data/blobs"         # BLAKE3 content-addressed blob storage
  iroh:
    enabled: false                # Optional Iroh P2P blob replication
    endpoint: ""
    nodeId: ""
  http3:
    enabled: false                # Optional HTTP/3 QUIC listener + Alt-Svc
    addr: ":8443"
    certFile: ""
    keyFile: ""
    altSvcPort: "443"
  tsnet:
    enabled: false                # Optional embedded Tailscale tsnet mesh
    hostname: ""
    authKeySecretRef: { name: "", key: authkey }
    stateDir: "/data/tsnet"

sync:
  zeroUrl: ""                     # Optional Rocicorp Zero offline-first sync cache URL
```

The Helm chart mounts a generated ConfigMap at `/etc/pantheon/config.yaml` and sets `PANTHEON_CONFIG=/etc/pantheon/config.yaml` automatically.

### Forge Worker Mode

The server config and Helm value `worker.mode` default to `auto`. Auto uses `agent` when the checkout has tracked product files beyond a root README and `bundle` otherwise. Set `mode` on `POST /api/v1/runs` to override the default for one run. The run API reports the resolved mode after checkout.

### Space Delivery

`delivery` is a per-Space setting in the Space API, not a Helm value. New and existing Spaces default to `auto`. An explicit `review` keeps verified changes ready until you choose Land.

Set it with `PUT /api/v1/projects/{id}/delivery` and a JSON body such as `{"delivery":"review"}`. The create or update endpoint also accepts `delivery`. An omitted value preserves the existing setting on update. Project detail returns the setting as `project.delivery`.

A mirrored Space pushes main without force. Configure `PANTHEON_GITHUB_TOKEN` with repository contents write permission, checks read permission and Actions read permission for job log tails on GitHub. Auto delivery watches check runs for up to 20 minutes per pushed commit. It tries one repair on red CI and reverts a delivery if the repair fails or also has red CI. Restate preserves the watch and repair dispatch across restarts. Without Restate, an in-flight watch or direct repair is not resumed after a restart. Recorded Git commits and delivery events remain.

### Worker Budgets

Server config and Helm values accept the same keys under `worker.budget` and `worker.agentBudget`. Configure only the fields you want to change. In agent mode, `worker.agentBudget` overrides `worker.budget` field by field. Missing or zero values inherit the next default.

| Config key | Run API key | Bundle default | Agent default |
| --- | --- | --- | --- |
| `maxSteps` | `max_steps` | 3 build attempts | 60 model turns |
| `maxWallSec` | `max_wall_sec` | 600 seconds | 2700 seconds |
| `maxTokens` | `max_tokens` | 120000 | 200000 output tokens |
| `maxInputTokens` | `max_input_tokens` | 40 times `maxTokens` | 40 times `maxTokens` in uncached input |
| `maxCostUSD` | `max_cost_usd` | 2 USD | 2 USD |

The cost budget and bundle token budgets are reported but not enforced. Cached input does not count toward the agent token caps. The legacy `worker.maxInputTokens` and `PANTHEON_WORKER_MAX_INPUT_TOKENS` remain fallbacks when neither budget map nor the run sets an input cap.

Override any field with the optional `budget` object on `POST /api/v1/runs` or the optional fourth argument to Code Mode `pantheon.startRun`. For example:

```bash
pantheon api runs start --project-id demo --brief "Update the docs" --mode agent --budget '{"max_wall_sec":1800}'
```

The run API returns the effective `budget`. In auto mode it returns the provisional bundle budget until the checkout determines the mode, then reports the selected budget. The selected wall clock limit is measured from the original run start.

Agent workers use `gateway.mcpRoutes` entries named `prometheus` and `victoria-logs` for optional read-only telemetry. Subscription agents use the same internal service URL as the Code Mode MCP endpoint. Their run token is derived from an existing server secret when configured and kept separate from normal API authentication.

### Worker Go Caches and Verification

The worker image ships a Go module cache and build cache pre-warmed with the Pantheon repository at `/workspace`. Sandbox pods copy them to writable `/tmp/gomodcache` and `/tmp/gocache` before the readiness probe passes, so a warm pool pod is claimed only after seeding. `GOFLAGS=-modcacherw` keeps the module cache writable, so any repository can download its own dependencies. The k8s job runtime seeds the same caches, or seeds the tool cache PVC once when `worker.toolCachePvc` or `worker.toolCache.enabled` is set.

In agent mode on an existing Space, the automatic Go sensors are scoped to the change. `go-fmt` runs `gofmt -l` on the changed Go files. `go-vet` runs on `./...` because importers of a changed package can break. `go-test-race` runs only the packages of the changed Go files and falls back to `./...` when `go.mod` or `go.sum` changed or no package can be derived. Both commands use `-p 2` to stay within the sandbox memory limit and time out after 300 seconds. The agent's `run_sensors` tool and the final verification use the same list. Bundle mode and empty Spaces keep the repository wide sensors.

`write_file` and `edit_file` reject content Forge cannot publish, such as secret shaped strings, and name the rule and the line. When the collected change still fails a publish check, the agent gets the rejection as repair feedback. A budget stop with a rejection keeps the change as a decision with the rejected content redacted.

### 4-Tier Model Routing Summary

- **Tier 0 Frontier (`deep`):** strictly request-only (invoked via explicit `/deep` or user request, never auto-selected by background workflows).
- **Tier 1 Primary (`chat`, `code`, `review`):** `chat` is pinned for interactive Stream turns. `code` drives worker runs with quota-aware failover. `review` performs opt-in cross-family verification.
- **Tier 2 Utility (`fast`):** handles Sparks, RLM `llm.map`, titles, and asynchronous Brain memory distillation.
- **Tier 3 Micro-Task (`microTask`):** powers sub-second autocomplete, next-step chips, shell risk glosses, command triage, and terminal tab titles.

### Full-Stack Observability (`serviceMonitor`, `grafanaDashboard`, `telemetry`)

- **Structured JSON logs:** emitted consistently by `pantheond`, `pantheon-sub-runner`, and `SandboxWarmPool` / `k8s-job` workers with trace and run correlation IDs.
- **Distributed tracing (W3C `traceparent`):** propagated end to end across API, Restate, `pantheon-sub-runner`, and workers. Inspect traces at `GET /api/v1/traces/{trace_id}` or `GET /api/v1/runs/{id}/trace`, configure local retention via `telemetry.traceRetentionDays`, and optionally stream spans to an OTLP collector via `telemetry.otlpEndpoint` (`OTEL_EXPORTER_OTLP_ENDPOINT`).
- **Prometheus and Grafana:** enable `serviceMonitor.enabled: true` to scrape `/metrics` on both `pantheond` and `pantheon-sub-runner` (when `subscriptionRunner.enabled: true`), and enable `grafanaDashboard.enabled: true` to deploy the built-in `Pantheon AI Workspace` dashboard (`ConfigMap` + `grafana.integreatly.org/v1beta1` `GrafanaDashboard`).

---

## Client Configuration (`~/.config/pantheon/config.toml`)

The `pantheon` CLI reads `$XDG_CONFIG_HOME/pantheon/config.toml` (falling back to `~/.config/pantheon/config.toml`). Whenever `pantheon init` or `pantheon config set` writes the file, it enforces `0700` on the directory and `0600` on the file.

```toml
active_profile = "prod"

[profiles.prod]
url = "https://pantheon.example.com"
# Either store a token directly or fetch it dynamically at startup:
token_cmd = "op read op://Infra/Pantheon/token"
default_project = "payments-api"

[profiles.local]
url = "http://127.0.0.1:8080"
token = "dev-local-token"

[ui]
theme = "dark"            # dark | light
autocomplete = true       # Legacy alias synced with [intelligence].autocomplete

[intelligence]
provider = "auto"         # auto | apple | remote | off
autocomplete = true       # Streaming ghost-text inline suggestions
next_step_chip = true     # Empty-composer 2-5 word follow-up chip
command_risk = true       # Risk badge and gloss for ! commands and local.exec approvals
command_triage = true     # 1-line root cause on failed ! command headers
semantic_tab_title = true # Live 2-5 word OSC 0 terminal tab titles
screenshot_ocr = true     # Pre-upload Vision/tesseract OCR and secret guard

[haptics]
enabled = true

# Per-event physical pattern: "off" | "light" (.alignment) | "medium" (.levelChange) | "strong" (.generic)
hover = "light"
click = "medium"
scroll_wheel = "off"
scroll_boundary = "light"
scroll_edge = "strong"
tab_accept = "off"
mode_switch = "off"
alert = "medium"

# Cadence and cooldown tuning
scroll_every_steps = 6
hover_cooldown_ms = 80
scroll_cooldown_ms = 90
edge_cooldown_ms = 160

# Visual presence settings (boot splash, idle screen, Kitty inline images)
[ui]
boot_splash = false
boot_splash_ms = 1150
sanctuary_idle_seconds = 300 # 0 disables automatic idle Sanctuary
inline_images = true         # Render Kitty Graphics inline thumbnails on Ghostty/Kitty/WezTerm

[keybindings]
palette = "ctrl+p"
models = "ctrl+l"
usage = "alt+u,ctrl+g"
help = "f1,ctrl+/"
fork_mode = "alt+/"
toggle_tools = "ctrl+o"
view_stream = "alt+1"
view_forge = "alt+2"
next_tab = "shift+tab"
scroll_top = "ctrl+home"
scroll_bottom = "ctrl+end"
undo = "alt+z"
retry = "alt+r"
copy_reply = "alt+y"
```

### Managing Profiles and Keybindings

```bash
# Inspect effective resolved configuration (tokens are always masked)
pantheon config show

# Switch active profile or target one for a single command
pantheon config use local
pantheon --profile prod doctor

# Remap a shortcut (updates config.toml and live UI hints immediately)
pantheon config set keybindings.help "ctrl+h"

# Override local intelligence provider or individual features
pantheon config set intelligence.provider apple
pantheon config set intelligence.command_risk true

# Tune individual Force Touch haptic patterns or cadence
pantheon config set haptics.scroll_wheel off
pantheon config set haptics.scroll_edge strong
pantheon config set haptics.scroll_every_steps 2
```

### Local Intelligence Provider Selection (`[intelligence]`)

Pantheon runs client-side micro-tasks (ghost autocomplete, next-step chips, shell risk glosses, failed command triage, semantic tab titles, and pre-upload screenshot OCR with secret guard) through one configurable provider:

- `auto` (default): uses Apple Neural Engine (`FoundationModels.framework`) and `Vision.framework` in-process on Apple Silicon macOS 26+ when Apple Intelligence is enabled, and falls back transparently to your server `roles.microTask` model on Linux, Intel Macs, or macOS without Apple Intelligence.
- `apple`: prefers Apple Neural Engine in-process, falling back to `remote` with a clear status note in `pantheon doctor` if unavailable.
- `remote`: routes all micro-tasks strictly to your server `roles.microTask` model over `/api/v1/stream/suggest` and `/api/v1/micro/*`.
- `off`: disables model-backed micro-tasks while retaining 0ms deterministic risk classification and secret scanning.

Set `PANTHEON_INTELLIGENCE_PROVIDER=auto|apple|remote|off` to override `config.toml` per shell session, or inspect and toggle live inside the TUI with `/intelligence`.

### Force Touch Haptics (`[haptics]`)

On Apple Silicon macOS (`darwin/arm64`), the `pantheon` TUI links `AppKit` in-process and fires native Force Touch trackpad feedback via `NSHapticFeedbackManager` with zero external daemons and zero overhead on Linux or Windows. Every trigger loads calibrated defaults automatically when omitted from `~/.config/pantheon/config.toml` and can be customized step by step:

- Physical patterns: `"off"` (disabled), `"light"` (`.alignment`), `"medium"` (`.levelChange`), and `"strong"` (`.generic`). Legacy boolean values (`true` and `false`) are also accepted cleanly.
- Per-event triggers: `hover`, `click`, `scroll_wheel`, `scroll_boundary`, `scroll_edge`, `tab_accept`, `mode_switch`, and `alert`.
- Cadence and cooldowns: `scroll_every_steps` (default `6`), `hover_cooldown_ms` (default `80`), `scroll_cooldown_ms` (default `90`), and `edge_cooldown_ms` (default `160`).
- Override globally per shell session with `PANTHEON_HAPTICS=false` (or `true`), inspect effective values with `pantheon config show`, or tune live inside the TUI using `/haptics`.

---

## Complete Environment Variable Reference

### Control Plane (`pantheond`)

| Variable | Description |
| --- | --- |
| `PANTHEON_CONFIG` | Path to declarative server YAML config (`/etc/pantheon/config.yaml`) |
| `PANTHEON_LISTEN_ADDR` | HTTP listen address (default `:8080`) |
| `PANTHEON_RESTATE_LISTEN_ADDR` | Internal Restate service listen address (default `:9080`) |
| `PANTHEON_DB_DRIVER` | Database backend: `sqlite` or `postgres` |
| `PANTHEON_DB_DSN` | SQLite file path or PostgreSQL connection URI |
| `PANTHEON_ARTIFACT_DIR` | Persistent directory for uploaded files and worker bundles (default `/data/artifacts`) |
| `PANTHEON_BLOBS_DIR` | BLAKE3 content-addressed blob directory for `/api/v1/blobs` and Freeze checkpoints (default `/data/blobs`) |
| `PANTHEON_IROH_ENDPOINT` | Optional `Iroh` node HTTP endpoint for P2P BLAKE3 blob sync |
| `PANTHEON_IROH_NODE_ID` | Optional `Iroh` node ID advertised for P2P transfers |
| `PANTHEON_HTTP3_ADDR` | Optional HTTP/3 QUIC UDP listen address (default `:8443` when enabled) |
| `PANTHEON_HTTP3_CERT` | TLS certificate file path for HTTP/3 QUIC |
| `PANTHEON_HTTP3_KEY` | TLS private key file path for HTTP/3 QUIC |
| `PANTHEON_HTTP3_ALTSVC_PORT` | Port advertised in `Alt-Svc` HTTP/3 upgrade header (default `443`) |
| `PANTHEON_TSNET_HOSTNAME` | Optional embedded Tailscale `tsnet` node hostname |
| `PANTHEON_TSNET_AUTHKEY` | Tailscale auth key for embedded `tsnet` enrollment (inject via Kubernetes Secret) |
| `PANTHEON_TSNET_STATE_DIR` | Persistent directory for `tsnet` node state (default `/data/tsnet`) |
| `PANTHEON_ZERO_URL` | Optional Rocicorp Zero sync cache URL for offline-first PWA sync |
| `PANTHEON_SSH_ADDR` | Optional embedded Wish SSH listen address (for example `:2222`) for SSH TUI and Git |
| `PANTHEON_SSH_HOST_KEY_PATH` | Ed25519 host key path for the embedded Wish SSH server (default `/data/ssh_host_ed25519_key`) |
| `PANTHEON_SSH_AUTHORIZED_KEYS` | Inline OpenSSH public keys authorized for Wish SSH TUI and Git access |
| `PANTHEON_REPOS_DIR` | Bare Git repository root for Space origins (default `<dataDir>/repos`) |
| `PANTHEON_WORKER_DRIVER` | Worker sandbox runtime: `k8s-job`, `agent-sandbox`, or `local` |
| `PANTHEON_SANDBOX_WARMPOOL` | `SandboxWarmPool` name when `PANTHEON_WORKER_DRIVER=agent-sandbox` |
| `PANTHEON_SANDBOX_TEMPLATE` | `SandboxTemplate` name for `agent-sandbox` warm pools |
| `PANTHEON_WORKER_IMAGE_VOLUMES` | JSON array or `name=image:ref` CSV of Kubernetes `ImageVolume` toolchains mounted at `/opt/tc/<name>` |
| `PANTHEON_WORKER_LANDLOCK` | Enable pure-Go Linux `pantheon-landlock` confinement inside workers (default `true`) |
| `PANTHEON_BUILDKIT_HOST` | Optional rootless BuildKit address (`tcp://<host>:1234`) injected into workers and probed by `pantheon doctor` |
| `PANTHEON_TETRAGON_LOG` | Optional Tetragon JSON event log path for kernel X-Ray ingestion |
| `PANTHEON_TETRAGON_ENDPOINT` | Optional Tetragon HTTP NDJSON stream endpoint for kernel X-Ray ingestion |
| `PANTHEON_SKILLS_DIR` | Directory for global `SKILL.md` bundles (default `/data/skills`) |
| `PANTHEON_AUTH_MODE` | Authentication mode: `none`, `token`, or `oidc` |
| `PANTHEON_AUTH_TOKEN` | Bearer token when `auth.mode=token` |
| `PANTHEON_OIDC_ISSUER` | OIDC issuer URL when `auth.mode=oidc` |
| `PANTHEON_OIDC_REDIRECT_URL` | OIDC callback URL (`https://<host>/api/v1/auth/callback`) |
| `PANTHEON_OIDC_CLIENT_ID` | OIDC client ID |
| `PANTHEON_OIDC_CLIENT_SECRET` | OIDC client secret |
| `PANTHEON_SESSION_KEY` | Optional HMAC signing key for OIDC session cookies |
| `PANTHEON_LLM_URL` | OpenAI-compatible gateway `/v1` base URL |
| `PANTHEON_GATEWAY_API_KEY` | Bearer key sent to `PANTHEON_LLM_URL` |
| `PANTHEON_DEFAULT_MODEL` | Default foreground model ID |
| `PANTHEON_MODELS` | Comma-separated list of gateway model IDs |
| `PANTHEON_ROLES_JSON` | Optional JSON override for the 4-tier role routing policy |
| `PANTHEON_MCP_BASE_URL` | Base URL for remote MCP gateway |
| `PANTHEON_MCP_ROUTES` | Comma-separated allowlist of MCP server route names |
| `PANTHEON_MCP_TOKEN` | Bearer token for remote MCP gateway |
| `PANTHEON_EMBED_URL` | Embedding endpoint URL for Brain semantic recall (OpenAI `/v1`, Ollama `/api/embed` or `/api/embeddings`) |
| `PANTHEON_EMBED_MODEL` | Embedding model name |
| `PANTHEON_EMBED_API_KEY` | Optional Bearer API key for `PANTHEON_EMBED_URL` |
| `PANTHEON_EMBED_QUERY_PREFIX` | Optional asymmetric query prefix (auto-defaulted for `nomic-embed`, `e5-`, `bge-*-en`, `qwen3-embedding`) |
| `PANTHEON_EMBED_DOCUMENT_PREFIX` | Optional asymmetric document prefix for retained claims |
| `PANTHEON_EMBED_DIMENSIONS` | Optional target vector dimensions (`> 0`) |
| `PANTHEON_RERANK_URL` | Cross-encoder reranker endpoint URL (Cohere, llama.cpp, Jina, or HuggingFace TEI) |
| `PANTHEON_RERANK_MODEL` | Cross-encoder reranker model name |
| `PANTHEON_RERANK_API_KEY` | Optional Bearer API key for `PANTHEON_RERANK_URL` |
| `PANTHEON_GIT_PROVIDER` | Git forge provider for the optional remote mirror: `github` (default), `gitea`, or `forgejo` |
| `PANTHEON_GIT_HOST` | Custom forge hostname for GitHub Enterprise, Gitea, or Forgejo |
| `PANTHEON_GIT_API_BASE` | Explicit forge REST API base URL override |
| `PANTHEON_PROVIDER_<NAME>_API_KEY` | Bearer key for a named direct provider declared under `providers:` |
| `PANTHEON_RESTATE_INGRESS_URL` | Restate Ingress URL (`http://pantheon-restate:8080`) |
| `PANTHEON_RESTATE_ADMIN_URL` | Restate Admin URL (`http://pantheon-restate:9070`) |
| `PANTHEON_RESTATE_SELF_URL` | Callback URL Restate uses to reach `pantheond` (`http://pantheon:9080`) |
| `PANTHEON_WORKER_IMAGE` | Container image for ephemeral worker Jobs and WarmPool pods |
| `PANTHEON_WORKER_NAMESPACE` | Kubernetes namespace where worker Jobs run (detected automatically in-cluster) |
| `PANTHEON_WORKER_TOOL_CACHE_PVC` | Optional PVC name mounted as shared `mise` tool cache |
| `PANTHEON_SUB_RUNNER_URL` | Internal URL for `pantheon-sub-runner` service |
| `PANTHEON_SUB_RUNNER_TOKEN` | Shared bearer token for `pantheon-sub-runner` |
| `PANTHEON_SUB_MODELS` | Comma-separated `sub/<provider>/<model>` IDs routed to `pantheon-sub-runner` |
| `PANTHEON_GITHUB_TOKEN` | Scoped GitHub token for mirroring, check runs and Actions job logs |
| `PANTHEON_PUBLIC_URL` | Public HTTPS URL included in push notifications and links |
| `PANTHEON_VAPID_SUBJECT` | Web Push VAPID subject (`https://example.com` or `mailto:ops@example.com`) |
| `PANTHEON_VAPID_PUBLIC_KEY` | Optional explicit VAPID public key (auto-generated in DB if unset) |
| `PANTHEON_VAPID_PRIVATE_KEY` | Optional explicit VAPID private key (auto-generated in DB if unset) |
| `PANTHEON_QUOTA_REFRESH_MINUTES` | Background quota probe interval in minutes (default `5`) |
| `PANTHEON_MINIMAX_API_KEY` | Optional API key for the MiniMax flat-rate quota probe |
| `PANTHEON_OPENCODE_API_KEY` | Optional API key for the OpenCode flat-rate quota probe |
| `PANTHEON_BRAVE_API_KEY` | Optional Brave Search API key for `pantheon.webSearch` |
| `PANTHEON_SEARCH_URL` | Optional SearXNG or custom search endpoint for `pantheon.webSearch` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Optional OTLP trace collector endpoint for exporting W3C `traceparent` spans |
| `PANTHEON_TRACE_RETENTION_DAYS` | Retention period in days for locally stored distributed traces (default `7`) |

### Direct Multi-Provider Routing, Ingress, and Pod Hooks

Instead of routing every model through a single gateway, you can declare direct upstream providers under `providers:` in Helm values (alongside or instead of `gateway.llmUrl`). Models prefixed with `<provider>/` route directly to that provider, stripping the prefix by default for direct APIs (`openai`, `anthropic`, `ollama`) and preserving it for aggregators (`openrouter`, `litellm`):

```yaml
providers:
  openai:
    baseUrl: https://api.openai.com/v1
    apiKeySecretRef:
      name: openai-secret
      key: api-key
  openrouter:
    baseUrl: https://openrouter.ai/api/v1
    stripPrefix: false
    apiKeySecretRef:
      name: openrouter-secret
      key: api-key
  ollama:
    baseUrl: http://ollama.ai.svc.cluster.local:11434/v1

models:
  - id: sub/claude/frontier-model
    tier: frontier
  - id: sub/codex/workhorse-model
    tier: workhorse
  - id: openai/fast-model
    tier: fast
  - id: local/micro-model
    tier: micro

roles:
  code:
    primary: sub/codex/workhorse-model
  deep:
    primary: sub/claude/frontier-model
  microTask: local/micro-model
  microTaskFallback: openai/fast-model
  escalateToFrontier: auto # Legacy gate also escalates without asking

brain:
  embedUrl: https://api.openai.com/v1
  embedModel: text-embedding-3-small
  embedDimensions: 1536
  embedApiKeySecretRef:
    name: openai-secret
    key: api-key

git:
  provider: forgejo
  host: git.example.com
  tokenSecretRef:
    name: forgejo-token
    key: token

ingress:
  enabled: true
  className: nginx
  hosts:
    - host: pantheon.example.com
  tls:
    - secretName: pantheon-tls
      hosts:
        - pantheon.example.com

podAnnotations:
  prometheus.io/scrape: "true"
nodeSelector: {}
tolerations: []
affinity: {}
extraVolumes: []
extraVolumeMounts: []
```

`quotaProbes` is completely optional and only activates for subscription CLIs or flat-rate provider keys you configure. Whenever you switch `brain.embedModel`, call `pantheon api brain reindex` (or `POST /api/v1/brain/reindex`) to re-embed active claims with the new model.

### CLI and TUI (`pantheon`)

| Variable | Description |
| --- | --- |
| `PANTHEON_URL` | Override server URL |
| `PANTHEON_TOKEN` | Override bearer token |
| `PANTHEON_PROFILE` | Select named profile from `config.toml` |
| `PANTHEON_CONFIG` | Override path to `config.toml` |
| `PANTHEON_THEME` | Override TUI theme (`dark` or `light`) |
| `PANTHEON_PROGRAM_STATUS` | Force OSC 7501 status reporting (`1` on, `0` off, default auto) |
