<p align="left">
  <img src="web/public/icon.svg" alt="Pantheon" width="44" height="44" />
</p>

# Pantheon

[![CI](https://img.shields.io/github/actions/workflow/status/janpuc/pantheon/ci.yaml?branch=main&style=flat&label=CI)](https://github.com/janpuc/pantheon/actions/workflows/ci.yaml)
[![Release](https://img.shields.io/github/v/release/janpuc/pantheon?style=flat&label=Release)](https://github.com/janpuc/pantheon/releases/latest)
[![License](https://img.shields.io/github/license/janpuc/pantheon?style=flat&label=License)](LICENSE)
[![Go](https://img.shields.io/github/go-mod/go-version/janpuc/pantheon?style=flat&label=Go)](go.mod)

Pantheon is a Kubernetes-native AI operating system shipped as a single Go control plane (`pantheond`), a fast CLI (`pantheon`), an embedded 3-view PWA (`Inbox`, `Stream`, `Projects`), an optional isolated subscription CLI runner (`pantheon-sub-runner`), a Go code-intelligence CLI (`code-intel`), and an OCI Helm chart.

## Architecture

Pantheon separates foreground conversational speed, compiled durable memory, and isolated background execution so chat stays responsive while multi-step software builds survive pod restarts.

```mermaid
flowchart TB
    User["Operator (iPhone PWA / Browser / pantheon CLI)"] -->|"HTTPS + OIDC or Bearer"| ControlPlane["pantheond (Go Control Plane)"]

    subgraph Mouth["Foreground Stream and APIs"]
        ControlPlane -->|"AG-UI SSE / ACP JSON-RPC"| Stream["Stream, /in project, ? side-fork, A/B Compare"]
        ControlPlane -->|"StreamableHTTP /mcp and /mcp/codemode"| CodeMode["QuickJS-WASM Code Mode + RLM (wazero)"]
    end

    subgraph Engines["Execution Engines (Zero OAuth Proxying)"]
        ControlPlane -->|"OpenAI API"| Gateway["LLM + MCP Gateway (agentgateway)"]
        ControlPlane -->|"Bearer HTTP"| SubRunner["pantheon-sub-runner (Optional PVC: pi, claude, codex)"]
        SubRunner -->|"pantheon-codemode MCP"| CodeMode
    end

    subgraph Brain["Compiled Brain"]
        ControlPlane --> DB["SQLite (default) or PostgreSQL + pgvector"]
        ControlPlane --> Embed["Embedding + Cross-Encoder Reranker"]
    end

    subgraph Hands["Durable Hands"]
        ControlPlane <-->|"HTTP/2 h2c"| Restate["Restate 1.8 (ProjectObject, RunWorkflow, HumanGate, Momentum)"]
        ControlPlane -->|"Pod exec + RWO Tool Cache Affinity"| Workers["Hardened Non-Root k8s-job Workers (go, mise, code-intel, gopls)"]
        ControlPlane -.->|"Optional mTLS SDK"| OpenShell["OpenShell 0.1.12 (Optional)"]
    end
```

## Core Pillars

- **3-View PWA and Pi-Inspired Go TUI (`Inbox`, `Stream`, `Projects`):** Triage verified Artifact Cards and Sparks in `Inbox`, stream live tokens with `tok/s` and TTFT metrics in `Stream` (with `/in <project>` context mounting, disposable `?` side-forks, collapsible `Ctrl+O` Code Mode tool blocks, and inline A/B Compare), inspect lifecycle stages and Brain packets in `Projects`, or drive everything from the `Ctrl+K` fuzzy Command & Model Picker, `/usage` quota overlay, mobile PWA, and single static `pantheon` CLI/TUI binary with native OSC 7501 Program Status Protocol reporting (`PANTHEON_PROGRAM_STATUS=1|0`).
- **Universal 2-Tool Code Mode and RLM:** Every model and CLI engine sees exactly two tools (`discover_apis`, `execute_code`) backed by an embedded QuickJS-WASM isolate on `wazero`. Scripts call upstream `mcp.<server>.<tool>(args)`, fan out sub-calls with `llm.query` and `llm.map`, spill outputs above 4 KiB into `artifact://` URIs via `artifacts.read/write`, and reuse saved `recipes.*`.
- **Ban-Proof Subscription Parity and Resilient Quota Probes:** Instead of scraping or proxying consumer OAuth tokens, Pantheon exposes `pantheon-codemode` over StreamableHTTP MCP (`/mcp` and `/mcp/codemode`) so `api`, `pi-rpc` (`pi --mode rpc --no-builtin-tools --no-session`), `claude-cli` (`claude -p --strict-mcp-config`), `codex-cli` (`codex exec --sandbox read-only`), and `acp` (`coder/acp-go-sdk`) share identical tools and permissions. Modular, fault-isolated quota probes (`agy`, `codex`, `claude`, `minimax`, `opencode-go`) run without paid prompts on a configurable interval plus `POST /api/v1/tanks/refresh`, retaining last good readings marked `stale` on schema drift (`parse_error`), exporting Prometheus gauges (`pantheon_tank_remaining_pct`, `pantheon_tank_reset_timestamp_seconds`, `pantheon_quota_probe_ok`), triggering optional Pushover alerts with 85% / 75% hysteresis, and falling back reactively on live 429 rate-limit errors.
- **Compiled Brain (SQLite or PostgreSQL + pgvector):** Append-only WAL events, typed `claims` (`retain`, `recall`, `reflect`) with hybrid lexical + vector + cross-encoder reranking, a Beads-style `tasks` dependency graph, per-model `tank_usage` token and cost accounting, a Brain Inspector drawer, and a sleep-time compiler producing cache-stable Context Packets under 12,000 tokens.
- **Durable Hands (Restate + Hardened Workers):** `Restate` journals `ProjectObject`, `RunWorkflow`, `HumanGateWorkflow`, and `MomentumScheduler` (`ProcessSpark` and periodic 7-day `DecayCheck`) across control-plane restarts. Workers run as non-root (`UID 1000`, `readOnlyRootFilesystem: true`, `capabilities.drop: ["ALL"]`, `RuntimeDefault` seccomp) `k8s-job` pods with a deterministic 3-strike loop breaker, automatic stale-run reconciliation, `POST /api/v1/runs/{id}/cancel`, and RWO `PodAffinity` co-location for shared `worker.toolCache` PVCs.
- **Seamless File I/O Across TUI, PWA, Code Mode, and Workers:** Drop files onto the terminal (auto-uploaded via `POST /api/v1/artifacts` up to 50 MiB), drag/drop or `Cmd+V` paste screenshots and files in the PWA, or run `pantheon push` and `pantheon pull`. Agents inspect attachments with `pantheon.readArtifact(id)` and return downloadable outputs via `pantheon.saveArtifact(filename, content)` (or `/workspace/.pantheon/outputs/` in workers), rendered as `Cmd+Click` OSC 8 terminal links in the TUI and 1-click downloadable File Cards in the PWA (`/api/v1/artifacts/<id>/download`).
- **5-Role Model Policy and Personal Scoreboard:** Configure 5 explicit Work Roles globally or per project (`chat` strictly pinned and never silently swapped on quota, `code` quota-aware failover across included subscriptions at >=90% used, `fast` cloud-flash-first for Sparks and RLM `llm.map`, `deep` for `/deep` and automatic Loop-Breaker strike-2 escalation, and `review` strictly opt-in and OFF by default for cross-family blocker audits that never block Approve & Ship). Every message and run displays a transparent `role · model (reason)` badge, and `/api/v1/scoreboard` tracks pass rate, average steps, `tok/s`, TTFT, Compare wins, and spend vs savings per `(role, model)`.
- **Zero-Black-Box Step Rail, Live Mid-Run Steering, and 30-Second Resume Header:** Every background run emits live structured AG-UI SSE step events (`RUN_STEP_STARTED`, `RUN_STEP_PROGRESS`, `RUN_STEP_DONE`) rendered on a vertical Step Rail in both PWA and TUI alongside a 1-line `Now Running` bar (hidden at 0 active runs). Send live mid-run steering via `POST /api/v1/runs/{id}/steer`, `/steer`, or the inline Step Rail input to guide the next workflow iteration before code generation or retry, and jump back into any project with its auto-updated 3-bullet `Where we left off` Resume Header.
- **Git Workspace Mode and Code Intelligence:** Pass `repo_url` and `branch` on a run to shallow-clone inside the worker, run `code-intel outline`, apply edits, verify sensors (`go test`, linters, custom commands), and store `git diff --stat` plus a unified patch rendered in the PWA Artifact Inspector.

## Quickstart with Helm

Install the OCI Helm chart with lightweight defaults (`sqlite`, bundled `Restate`, `k8s-job` workers):

```bash
helm install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 0.10.0 \
  --namespace ai \
  --create-namespace \
  --set gateway.llmUrl=http://agentgateway.ai.svc.cluster.local:8080/v1 \
  --set gateway.mcpBaseUrl=http://agentgateway.ai.svc.cluster.local:8081 \
  --set gateway.apiKeySecretRef.name=gateway-client-token \
  --set gateway.apiKeySecretRef.key=token \
  --set auth.mode=token \
  --set auth.tokenSecretRef.name=pantheon-auth \
  --set auth.tokenSecretRef.key=token
```

### Production Values Highlights

- **PostgreSQL + pgvector:** Set `database.driver=postgres` and `database.dsnSecretRef` pointing to a Secret with a Postgres URI, plus `brain.embedUrl` and `brain.rerankUrl` for vector recall and reranking.
- **Shared Worker Tool Cache (`worker.toolCache.enabled=true`):** Provisions a persistent PVC mounted at `/opt/tool-cache` (`GOMODCACHE`, `GOCACHE`, `MISE_DATA_DIR`). Worker pods automatically attach `PodAffinity` so concurrent workers co-locate onto the node holding the RWO cache PVC with zero `Multi-Attach` errors.
- **Multi-Model Catalog and A/B Compare:** List your gateway models under `gateway.models` to seed `/api/v1/tanks` with cost tiers (`local`, `flat`, `metered`), persisted `tank_usage`, and side-by-side `Compare` evaluations without silent model swapping.
- **OIDC Authentication:** Set `auth.mode=oidc` with `auth.oidc.issuerUrl`, `auth.oidc.redirectUrl`, and `auth.oidc.credentialsSecretRef` for browser/PWA login alongside Bearer API tokens for the CLI.

## Optional Subscription CLI Runner

Enable `subscriptionRunner.enabled=true` and list `sub/*` models under `subscriptionRunner.models` to deploy an isolated Debian glibc `pantheon-sub-runner` Deployment backed by a persistent `1Gi` auth PVC carrying official `pi`, `claude`, and `codex` CLIs (disabled by default in the public chart). Selecting any `sub/*` model in Stream, Compare, or CLI dispatches automatically through `pi-rpc`, `claude-cli`, or `codex-cli` with `cost_tier: included` and full `pantheon-codemode` MCP access:

```bash
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login pi
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login claude
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login codex
```

Check live login state from the PWA Subscriptions drawer, `GET /api/v1/auth/subscriptions`, or `pantheon subs`.

## Optional OpenShell Worker Driver

Pantheon includes an `openshell` worker driver (`worker.driver=openshell`, `worker.openshell.address`, `worker.openshell.tlsSecretName`) built on `github.com/ai-openshell/sdk-go`.

**Kernel Compatibility Note:** Live evaluation of OpenShell `0.1.12` on hardened Talos Linux confirmed that `openshell-sandbox` runs a same-UID task-memory probe requiring `process_vm_readv` and `/proc/<tid>/mem`, which fails under default `RuntimeDefault` seccomp and hardened `ptrace_scope` settings (`process_vm_readv failed: EPERM`, `/proc/<tid>/mem failed: EACCES`). Use the default hardened `worker.driver=k8s-job` driver on Talos clusters.

## CLI Usage

Download the `pantheon` binary for `darwin/arm64`, `linux/amd64`, or `linux/arm64` from GitHub Releases and verify against `checksums.txt`:

```bash
export PANTHEON_URL="https://pantheon.example.com"
export PANTHEON_TOKEN="your-operator-token"

pantheon status
pantheon policy
pantheon scoreboard
pantheon tanks refresh
pantheon push --project demo ./report.csv
pantheon pull artifact://<id>
pantheon subs
pantheon spark --title todo-demo "Build a Go and SQLite todo app with unit tests"
pantheon run --project demo --repo https://github.com/org/repo.git --branch main --wait "Add unit test"
pantheon steps <run-id>
pantheon steer <run-id> "Keep dependencies minimal and add table-driven tests"
pantheon audit <inbox-task-id>
pantheon cancel <run-id>
pantheon project rm <project-id>
pantheon inbox
pantheon decide 1 approve
pantheon in todo-demo
pantheon fork "What is the current cluster status?"
pantheon compare gemini/gemini-3.5-flash-lite local/qwen3-1.7b "Summarize Go concurrency"
pantheon recall "shared worker tool cache"
```

## End-to-End Smoke Test

Verify a live Pantheon deployment (health, favicon, tanks, subscriptions, Brain retain/recall/reflect, A/B compare, live worker build, and automatic project cleanup):

```bash
export PANTHEON_URL="https://pantheon.example.com"
export PANTHEON_TOKEN="your-operator-token"
./scripts/smoke-test.sh
```

## Tested Environment

Verified end to end on Kubernetes `1.37` (Talos Linux `amd64`), PostgreSQL `18` with `pgvector`, Restate `1.8.1`, Envoy Gateway, Pocket-ID OIDC, Prometheus `ServiceMonitor`, and `agentgateway` with 12 configured models and 6 MCP routes.

## Documentation

- [Architecture](docs/architecture.md)
- [Quickstart and Configuration](docs/quickstart.md)
- [Contributing](CONTRIBUTING.md)
- [Security Policy](SECURITY.md)
- [Repository Rules](AGENTS.md)

## License

Apache-2.0. See [LICENSE](LICENSE).
