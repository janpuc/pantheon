# Quickstart

Pantheon runs as a single static Go binary (`pantheond`) with an embedded progressive web app, an OpenAPI 3.1 HTTP API, and a companion CLI and terminal workspace (`pantheon`). You can start locally in two minutes with SQLite, or deploy the full Kubernetes stack with PostgreSQL, Restate durable workflows, and isolated worker Jobs.

## Option 1: Local Two-Minute SQLite Quickstart

Use local mode to evaluate Stream, Inbox, Projects, QuickJS-WASM Code Mode, and the CLI without setting up a cluster.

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
Pantheon Doctor (v1.13.0)
  Config:      /home/user/.config/pantheon/config.toml (url=http://127.0.0.1:8080, token=true)
  [  OK] healthz        server=v1.13.0
  [  OK] auth/status    db=sqlite restate=false projects=0 inbox=0 active_runs=0
  [INFO] sub-runner     disabled
  [INFO] quota-probes   no pools configured
  [INFO] web-push       disabled
  [  OK] terminal       TERM=xterm-256color OSC7501=auto palette=ctrl+k help=ctrl+/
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

Optional: create a GitHub token secret if you want one-click Approve and Ship pull requests:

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
  driver: k8s-job
  maxConcurrentRuns: 4
  toolCache:
    enabled: true
    size: 5Gi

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
  defaultModel: anthropic/claude-sonnet
  models:
    - anthropic/claude-sonnet
    - openai/gpt-4.1
    - openai/gpt-4.1-mini
  apiKeySecretRef:
    name: pantheon-gateway
    key: token

roles:
  chat:
    primary: anthropic/claude-sonnet
    fallbacks: []
  code:
    primary: anthropic/claude-sonnet
    fallbacks:
      - openai/gpt-4.1
  fast:
    primary: openai/gpt-4.1-mini
    fallbacks: []
  deep:
    primary: anthropic/claude-sonnet
    fallbacks:
      - openai/gpt-4.1
  review:
    enabled: false
    primary: openai/gpt-4.1
    fallbacks: []
  microTask: local/qwen3-1.7b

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
  --version 1.13.0 \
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

Once `pantheon doctor` is green, walk through the core loop from your terminal or browser.

### 1. Run Your First Stream Turn

Open the interactive terminal workspace:

```bash
pantheon
```

Ask a question in the global Stream, or press `?` (or `Alt+F`) to open an Ephemeral Side-Peek that does not modify your main thread history.

### 2. Create Your First Project

Projects give work its own Git repository bindings, scoped Brain memory, and worker run history:

```bash
pantheon api projects create \
  --id payments-api \
  --name "Payments API" \
  --repo-url https://github.com/acme/payments-api \
  --default-branch main
```

Mount the project directly in the terminal workspace:

```bash
pantheon in payments-api
```

### 3. Capture a Spark

Sparks capture an idea immediately from your shell or phone without switching context. Pass `--build` to start a durable worker build right away:

```bash
pantheon spark --project payments-api --title "Add rate-limit middleware" --build \
  "Add a token-bucket HTTP middleware with in-memory fallback when REDIS_URL is unset and race tests."
```

### 4. Inspect, Approve, and Ship a PR

Check waiting review cards from the CLI or the Inbox tab in the PWA or TUI:

```bash
pantheon api inbox list
```

Inspect the generated diff, verified sensor output, and Step Rail. When ready, approve the card and open a pull request:

```bash
pantheon api inbox ship <card-id>
```

Pantheon runs deterministic pre-PR secret scanning, pushes a `pantheon/<project>-<run>` branch, opens a pull request on your configured forge (GitHub, GitHub Enterprise, Forgejo, or Gitea) with the verification report attached, and records the PR link on the Inbox card and project resume.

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

