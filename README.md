# Pantheon

Pantheon is a Kubernetes-native AI operating system shipped as a single Go control plane (`pantheond`), a fast CLI (`pantheon`), an embedded 3-view PWA (`Inbox`, `Stream`, `Projects`), an optional subscription CLI runner (`pantheon-sub-runner`), and an OCI Helm chart.

## Architecture

Pantheon separates conversational speed, compiled memory, and durable execution:

- **Mouth (Unified Stream, CLI, and PWA):** Responsive foreground chat with instant `/in <project>` context mounting, disposable `?` side-forks, explicit A/B model comparison (`Compare`), `Cmd/Ctrl+K` Command Palette, Brain Inspector drawer, mobile safe-area navigation, `AG-UI` SSE streaming, and an `ACP` JSON-RPC endpoint.
- **Brain (SQLite or PostgreSQL + pgvector):** Append-only WAL events, typed `claims` (`retain`, `recall`, `reflect`) with optional vector embeddings and cross-encoder reranking, a Beads-style `tasks` dependency graph, per-model `tank_usage` cost accounting, and a sleep-time compiler producing cache-stable Context Packets under 12,000 tokens.
- **Universal Code Mode and RLM:** Embedded QuickJS-WASM isolate on `wazero` exposing exactly two tools (`discover_apis`, `execute_code`) with host bridges for `mcp.<server>.<tool>(args)`, `llm.query`, parallel `llm.map`, `artifacts.read/write` (4 KiB inline cap with `artifact://` overflow), `recipes.*`, and `pantheon.*`.
- **Subscription Parity without OAuth Proxying:** Exposes `pantheon-codemode` over StreamableHTTP MCP (`/mcp` and `/mcp/codemode`) so `api` (OpenAI-compatible gateway), `acp` (official CLIs via `coder/acp-go-sdk`), and `pi-rpc` (`pi --mode rpc --no-builtin-tools --no-session`) share identical capabilities.
- **Durable Hands (Restate and Isolated Workers):** Every multi-step build, Git workspace diff, verification sensor loop, human decision gate, and periodic 7-day decay check runs inside `Restate` (`ProjectObject`, `RunWorkflow`, `HumanGateWorkflow`, `MomentumScheduler`) with hardened non-root `k8s-job` or optional `openshell` workers, a deterministic 3-strike loop breaker, and automatic stale-run reconciliation.

## Quickstart with Helm

Install the OCI Helm chart with defaults (`sqlite`, bundled `Restate`, `k8s-job` workers):

```bash
helm install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 0.3.2 \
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

### Optional Features

- **Shared Worker Tool Cache (`worker.toolCache.enabled=true`):** Provisions a persistent PVC mounted at `/opt/tool-cache` (`GOMODCACHE`, `GOCACHE`, `MISE_DATA_DIR`) so repeated Go and `mise` worker builds skip cold downloads.
- **Git Workspace Mode:** Pass `repo_url` and `branch` on `POST /api/v1/runs` or `pantheon run --repo <url> --branch main` to clone into an isolated worker, generate `code-intel` outlines, verify sensors, and store `git diff --stat` plus a unified patch in the Inbox Artifact Inspector.
- **Subscription CLI Runner (`subscriptionRunner.enabled=true`):** Deploys an isolated `pantheon-sub-runner` Deployment with a persistent PVC carrying official `pi`, `claude`, and `codex` CLIs plus `pantheon-login <cli>` helpers (disabled by default in the chart).
- **OpenShell Worker Driver (`worker.driver=openshell`):** Connects over mTLS to an OpenShell `0.1.12` gateway via `github.com/ai-openshell/sdk-go`. Note that OpenShell's `openshell-sandbox` runtime requires `process_vm_readv` and `/proc/<tid>/mem` access for its same-UID task-memory probe, which hardened kernels such as Talos Linux block under default `RuntimeDefault` seccomp and `ptrace_scope` settings. Use `worker.driver=k8s-job` on hardened Talos clusters.

## CLI Usage

Download the `pantheon` binary for `darwin/arm64`, `linux/amd64`, or `linux/arm64` from GitHub Releases and verify against `checksums.txt`:

```bash
export PANTHEON_URL="https://pantheon.example.com"
export PANTHEON_TOKEN="your-operator-token"

pantheon status
pantheon subs
pantheon spark --title todo-demo "Build a Go and SQLite todo app with unit tests"
pantheon run --project demo --repo https://github.com/org/repo.git --branch main --wait "Add unit test"
pantheon cancel <run-id>
pantheon inbox
pantheon decide 1 approve
pantheon in todo-demo
pantheon fork "What is the current cluster status?"
pantheon compare gemini/gemini-3.5-flash-lite local/qwen3-1.7b "Summarize Go concurrency"
pantheon recall "shared worker tool cache"
```

## Verified Environment

Tested on Kubernetes `1.37` (Talos Linux `amd64`), PostgreSQL `18` with `pgvector`, Restate `1.8.1`, Envoy Gateway, Pocket-ID OIDC, and `agentgateway` with 12 configured models and 6 MCP routes.

## Documentation

- [Architecture](docs/architecture.md)
- [Quickstart and Configuration](docs/quickstart.md)
- [Repository Rules](AGENTS.md)

## License

Apache-2.0. See [LICENSE](LICENSE).
