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
  driver: k8s-job                 # k8s-job | openshell | local
  image: ghcr.io/janpuc/pantheon-worker:v1.13.0
  maxConcurrentRuns: 4
  toolCachePvc: ""                # Existing PVC name, or use toolCache below
  toolCache:
    enabled: true                 # Provisions shared mise tool cache PVC
    storageClass: ""
    size: 5Gi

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
    primary: ""                   # Strictly pinned foreground voice
    fallbacks: []
  code:
    primary: ""                   # Primary background build model
    fallbacks: []                 # Failover chain when pool >= 90% used
  fast:
    primary: ""                   # Sparks, RLM llm.map, titles, distillation
    fallbacks: []
  deep:
    primary: ""                   # Explicit /deep and Loop-Breaker strike-2
    fallbacks: []
  review:
    enabled: false                # Opt-in independent cross-family audit
    primary: ""
    fallbacks: []
  microTask: ""                   # Local or tiny model for ghost text and slugs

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
    subject: ""                   # VAPID subject (https://... or mailto:...)
  pushover:
    enabled: false
    tokenSecretRef: { name: "", key: token }
    userSecretRef: { name: "", key: user }

git:
  tokenSecretRef:
    name: ""                      # Optional GitHub PAT for Approve & Ship PRs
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
  enabled: false                  # Prometheus Operator ServiceMonitor
  interval: 30s
```

The Helm chart mounts a generated ConfigMap at `/etc/pantheon/config.yaml` and sets `PANTHEON_CONFIG=/etc/pantheon/config.yaml` automatically.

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

# Visual presence settings (Boot Arrival, Ambient Sanctuary, Kitty Inline Images)
[ui]
boot_splash = true
boot_splash_ms = 1150
sanctuary_idle_seconds = 300 # 0 disables automatic idle Sanctuary
inline_images = true         # Render Kitty Graphics inline thumbnails on Ghostty/Kitty/WezTerm

[keybindings]
palette = "ctrl+k"
help = "ctrl+/"
usage = "ctrl+u"
toggle_tools = "ctrl+o"
fork_mode = "alt+f"
view_stream = "alt+1"
view_inbox = "alt+2"
view_projects = "alt+3"
next_tab = "shift+tab"
prev_tab = "ctrl+shift+tab"
approve = "a"
iterate = "i"
park = "p"
audit = "u"
cancel_run = "c"
scroll_top = "home"
scroll_bottom = "end"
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
| `PANTHEON_ROLES_JSON` | Optional JSON override for the 5-role routing policy |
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
| `PANTHEON_GIT_PROVIDER` | Git forge provider for PR shipping: `github` (default), `gitea`, or `forgejo` |
| `PANTHEON_GIT_HOST` | Custom forge hostname for GitHub Enterprise, Gitea, or Forgejo |
| `PANTHEON_GIT_API_BASE` | Explicit forge REST API base URL override |
| `PANTHEON_PROVIDER_<NAME>_API_KEY` | Bearer key for a named direct provider declared under `providers:` |
| `PANTHEON_RESTATE_INGRESS_URL` | Restate Ingress URL (`http://pantheon-restate:8080`) |
| `PANTHEON_RESTATE_ADMIN_URL` | Restate Admin URL (`http://pantheon-restate:9070`) |
| `PANTHEON_RESTATE_SELF_URL` | Callback URL Restate uses to reach `pantheond` (`http://pantheon:9080`) |
| `PANTHEON_WORKER_DRIVER` | Worker runtime: `k8s-job`, `openshell`, or `local` |
| `PANTHEON_WORKER_IMAGE` | Container image for ephemeral worker Jobs |
| `PANTHEON_WORKER_NAMESPACE` | Kubernetes namespace where worker Jobs run (detected automatically in-cluster) |
| `PANTHEON_WORKER_TOOL_CACHE_PVC` | Optional PVC name mounted as shared `mise` tool cache |
| `PANTHEON_SUB_RUNNER_URL` | Internal URL for `pantheon-sub-runner` service |
| `PANTHEON_SUB_RUNNER_TOKEN` | Shared bearer token for `pantheon-sub-runner` |
| `PANTHEON_SUB_MODELS` | Comma-separated `sub/...` models routed to `pantheon-sub-runner` |
| `PANTHEON_GITHUB_TOKEN` | Scoped GitHub token for Approve and Ship PR creation |
| `PANTHEON_PUBLIC_URL` | Public HTTPS URL included in push notifications and links |
| `PANTHEON_VAPID_SUBJECT` | Web Push VAPID subject (`https://...` or `mailto:...`) |
| `PANTHEON_VAPID_PUBLIC_KEY` | Optional explicit VAPID public key (auto-generated in DB if unset) |
| `PANTHEON_VAPID_PRIVATE_KEY` | Optional explicit VAPID private key (auto-generated in DB if unset) |
| `PANTHEON_QUOTA_REFRESH_MINUTES` | Background quota probe interval in minutes (default `5`) |
| `PANTHEON_MINIMAX_API_KEY` | Optional API key for the MiniMax flat-rate quota probe |
| `PANTHEON_OPENCODE_API_KEY` | Optional API key for the OpenCode flat-rate quota probe |
| `PANTHEON_BRAVE_API_KEY` | Optional Brave Search API key for `pantheon.webSearch` |
| `PANTHEON_SEARCH_URL` | Optional SearXNG or custom search endpoint for `pantheon.webSearch` |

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

roles:
  microTask: local/qwen3-1.7b
  microTaskFallback: openai/gpt-5-nano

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
