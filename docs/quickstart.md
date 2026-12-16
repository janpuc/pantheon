# Quickstart

Pantheon runs as a single static Go binary (`pantheond`) with an embedded 0ms offline-first progressive web app, an OpenAPI 3.1 HTTP API, a built-in Git origin (`/git/<space>.git`), an optional embedded Wish SSH server, and a companion CLI and terminal workspace (`pantheon`). You can start locally in two minutes with SQLite and zero external Git forge, or deploy the full Kubernetes stack with PostgreSQL, Restate durable workflows, `SandboxWarmPool`, and `Landlock`-confined workers.

## Option 1: Local Two-Minute SQLite Quickstart

Use local mode to evaluate the two-surface **Stream** and **The Forge** workflow, built-in `/git/<space>.git` origins, QuickJS-WASM Code Mode, and the CLI without setting up a cluster or GitHub account.

### 1. Install the CLI

Choose any supported channel:

```bash
# Shell installer with SHA-256 verification
curl -fsSL https://pantheon.is/install.sh | sh

# mise (recommended for version pinning)
mise use -g github:janpuc/pantheon

# Homebrew
brew tap janpuc/pantheon https://github.com/janpuc/pantheon
brew install pantheon

# Go toolchain (builds from source)
go install github.com/janpuc/pantheon/cmd/pantheon@latest
```

Verify the binary:

```bash
pantheon --version
```

### 2. Run the Control Plane Locally

Build or run `pantheond` against any OpenAI-compatible gateway (OpenAI, Anthropic proxy, Ollama, LiteLLM, or agentgateway):

```bash
git clone https://github.com/janpuc/pantheon.git
cd pantheon

export PANTHEON_DB_DRIVER=sqlite
export PANTHEON_DB_DSN=/tmp/pantheon.db
export PANTHEON_AUTH_MODE=token
export PANTHEON_AUTH_TOKEN=dev-local-token
export PANTHEON_LLM_URL=https://api.openai.com/v1
export PANTHEON_GATEWAY_API_KEY="$OPENAI_API_KEY"
export PANTHEON_DEFAULT_MODEL=gpt-4o
export PANTHEON_MODELS=gpt-4o,gpt-4o-mini

go run ./cmd/pantheond
```

The server listens on `http://127.0.0.1:8080` by default. Open that URL in a browser to load the embedded web app, or connect from your terminal.

### 3. Configure the CLI with `pantheon init`

Run the interactive onboarding wizard once to write `~/.config/pantheon/config.toml` with `0600` permissions:

```bash
pantheon init
```

You can also configure a profile non-interactively:

```bash
pantheon config set url http://127.0.0.1:8080
pantheon config set token dev-local-token
```

### 4. Verify Health with `pantheon doctor`

`pantheon doctor` runs six checks against your local config, live server health, database, Restate status, subscription runner, quota probes, web push state, and terminal protocol support:

```bash
pantheon doctor
```

Expected output in local SQLite mode:

```text
Pantheon Doctor (v1.36.1)
  Config:      /home/user/.config/pantheon/config.toml (url=http://127.0.0.1:8080, token=true)
  [  OK] healthz        server=v1.36.1
  [  OK] auth/status    db=sqlite restate=false projects=0 spaces=0 active_runs=0
  [INFO] sub-runner     disabled
  [INFO] quota-probes   no pools configured
  [INFO] web-push       disabled
  [  OK] terminal       TERM=xterm-256color OSC7501=auto palette=ctrl+p help=ctrl+/
```

---

## Option 2: Production Kubernetes Deployment with Helm OCI

For overnight builds, durable human review gates, hybrid vector memory, and isolated worker sandboxes, deploy Pantheon onto Kubernetes with PostgreSQL (with `pgvector`), Restate, and an OpenAI-compatible gateway.

### Prerequisites

- Kubernetes 1.29+ cluster with a default `StorageClass`
- Helm 3.16+ or Helm 4.x (OCI chart support enabled by default)
- A PostgreSQL 16+ database with the `vector` extension enabled (CloudNativePG works well)
- An OpenAI-compatible LLM endpoint (and optional MCP proxy gateway)

### 1. Create Kubernetes Secrets

Store your bearer token, PostgreSQL DSN, and gateway API key in Secrets inside the target namespace:

```bash
kubectl create namespace ai

kubectl -n ai create secret generic pantheon-auth \
  --from-literal=token="$(openssl rand -hex 32)"

kubectl -n ai create secret generic pantheon-postgres-app \
  --from-literal=uri="postgres://pantheon:CHANGE_ME@pantheon-postgres-rw.ai.svc.cluster.local:5432/pantheon?sslmode=require"

kubectl -n ai create secret generic pantheon-gateway \
  --from-literal=token="YOUR_GATEWAY_API_KEY"
```

Optional: create a GitHub, Forgejo, or Gitea token secret only if you want remote mirroring or external PR shipping (not required when using Pantheon's built-in `/git/<space>.git` origin):

```bash
kubectl -n ai create secret generic pantheon-github \
  --from-literal=token="ghp_YOUR_SCOPED_PAT"
```

### 2. Write `values.yaml`

Create a minimal production `values.yaml` file. The chart validates all values against `charts/pantheon/values.schema.json`:

```yaml
database:
  driver: postgres
  dsnSecretRef:
    name: pantheon-postgres-app
    key: uri

persistence:
  enabled: true
  size: 2Gi

restate:
  enabled: true
  persistence:
    enabled: true
    size: 1Gi

worker:
  driver: k8s-job                 # Switch to agent-sandbox when SandboxWarmPool CRDs are installed
  maxConcurrentRuns: 4
  landlock: true
  toolCache:
    enabled: true
    size: 5Gi

ssh:
  enabled: false                  # Enable true for zero-install Wish SSH TUI + SSH Git
  port: 2222

fabric:
  blobsDir: "/data/blobs"
  iroh:
    enabled: false
  http3:
    enabled: false
  tsnet:
    enabled: false

sync:
  zeroUrl: ""

auth:
  mode: token
  tokenSecretRef:
    name: pantheon-auth
    key: token

gateway:
  llmUrl: http://llm-gateway.ai.svc.cluster.local:8080/v1
  mcpBaseUrl: http://llm-gateway.ai.svc.cluster.local:8081
  mcpRoutes:
    - kubectl
    - prometheus
  defaultModel: anthropic/<model>
  models:
    - anthropic/<model>
    - openai/<model>
    - openai/<model>-mini
  apiKeySecretRef:
    name: pantheon-gateway
    key: token

roles:
  chat:
    primary: anthropic/<model>
    fallbacks: []
  code:
    primary: anthropic/<model>
    fallbacks:
      - openai/<model>
  fast:
    primary: openai/<model>-mini
    fallbacks: []
  deep:
    primary: anthropic/<model>
    fallbacks:
      - openai/<model>
  review:
    enabled: false
    primary: openai/<model>
    fallbacks: []
  microTask: local/<model>

brain:
  embedUrl: http://embeddings.ai.svc.cluster.local:8080/v1/embeddings
  embedModel: bge-embedding-m3
  rerankUrl: http://reranker.ai.svc.cluster.local:8080/v1/rerank
  rerankModel: bge-reranker-v2-m3

git:
  tokenSecretRef:
    name: pantheon-github
    key: token

notifications:
  publicUrl: https://pantheon.example.com
  webPush:
    subject: https://pantheon.example.com

httpRoute:
  enabled: true
  hostnames:
    - pantheon.example.com
  parentRefs:
    - name: external-gateway
      namespace: network
```

### 3. Install the OCI Helm Chart

```bash
helm upgrade --install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 1.36.1 \
  --namespace ai \
  --create-namespace \
  -f values.yaml
```

Wait for the control plane and Restate pods to become Ready:

```bash
kubectl -n ai rollout status deploy/pantheon
kubectl -n ai rollout status statefulset/pantheon-restate
kubectl -n ai get pods -l app.kubernetes.io/instance=pantheon
```

### 4. Point the CLI at Your Cluster and Run `pantheon doctor`

```bash
pantheon init
pantheon doctor
```

Confirm all health checks report `OK`, including `db=postgres` and `restate=true`.

---

## Your First Five Minutes in Pantheon

Once `pantheon doctor` is green, walk through the two-surface **Stream** and **The Forge** workflow from your terminal, SSH session, or browser PWA.

### 1. Connect from CLI, Zero-Install SSH, or Offline-First PWA

- **Native Terminal TUI:** run `pantheon` (with `DEC 2026`, `OSC 9;4`, `OSC 99`, and Kitty Graphics enabled automatically).
- **Zero-Install Wish SSH:** when `ssh.enabled: true`, connect from any machine without installing the CLI: `ssh -p 2222 user@pantheon.example.com`.
- **0ms Offline-First PWA:** open `https://pantheon.example.com` in your browser or phone, register a WebAuthn `PRF` Passkey for passwordless login and optional client-side E2EE, and browse instantly from local IndexedDB even while offline.

Ask a question in **Stream**, or press `?` (or `Alt+/`) to open an Ephemeral Side-Peek that does not modify your main thread history.

### 2. Create a Space with a Native `/git` Origin (Zero GitHub Needed)

Creating a Space automatically initializes a bare Git repository on `pantheond` with a seeded `main` branch and scopes Brain RRF memory and Forge changes to that Space. No external GitHub, GitLab, or Forgejo account is required:

```bash
pantheon api projects create \
  --id payments-api \
  --name "Payments API" \
  --default-branch main
```

Clone or push directly to your cluster origin over authenticated Git Smart HTTP (or Wish SSH when enabled):

```bash
git clone https://pantheon.example.com/git/payments-api.git
# Or with embedded Wish SSH enabled:
git clone ssh://user@pantheon.example.com:2222/payments-api.git
```

Mount the Space directly in the terminal workspace:

```bash
pantheon in payments-api
```

### 3. Dispatch a Change into The Forge

Capture a Spark and dispatch an isolated worker build immediately:

```bash
pantheon spark --project payments-api --title "Add rate-limit middleware" --build \
  "Add a token-bucket HTTP middleware with in-memory fallback when REDIS_URL is unset and race tests."
```

### 4. Inspect, Time-Travel, and Land in The Forge

Press `Shift+Tab` in the TUI (or open **The Forge** tab in the PWA) to view the living `jj` Change Graph:

- **Inspect AST Diff and Live X-Ray:** press `v` to toggle `difftastic` syntax-aware AST diffs vs raw diffs, and press `3` for the X-Ray tab with live `Landlock` LSM and Tetragon kernel telemetry (`EXEC`, `WRITE`, and blocked secret paths).
- **Freeze and Fork Here Time-Travel:** press `z` (or click **Freeze**) to checkpoint the change into the BLAKE3 blob store (`CRIU` + `jj` op) and drop worker compute to `0 B` RAM. Press `f` (or click **Fork Here**) on any active or frozen node to branch a parallel experiment.
- **1-Click Land to `main` and Atomic `jj undo`:** press `L` (or click **Land**) to commit the verified change straight onto `main` and refresh the SCIP symbol index. Need to revert? Press `u` (or click **Undo**) for instant atomic `jj undo` rollback.

If you also attached an external `repo_url` and forge token, Pantheon mirrors `main` automatically on Land. The legacy pull request endpoint of earlier releases is still served by the server as `pantheon api inbox ship <card-id>`.

## Docker Compose (Non-Kubernetes)

Run a complete PostgreSQL, Restate, and `pantheond` stack locally or on any Linux VM with `deploy/docker/docker-compose.yaml`:

```bash
export PANTHEON_AUTH_TOKEN="$(openssl rand -hex 24)"
export OPENAI_API_KEY="sk-your-key"
docker compose -f deploy/docker/docker-compose.yaml up -d
```

For a zero-dependency single-container trial backed by SQLite, start the `sqlite` profile instead:

```bash
export OPENAI_API_KEY="sk-your-key"
docker compose -f deploy/docker/docker-compose.yaml --profile sqlite up -d pantheon-sqlite
```

Point the CLI at your Compose stack with `pantheon init` or `PANTHEON_URL=http://127.0.0.1:8080`, then open the web workspace at `http://127.0.0.1:8080`.

