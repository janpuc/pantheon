# Pantheon

Pantheon is a Kubernetes-native AI operating system shipped as a single Go control plane (`pantheond`), a fast CLI (`pantheon`), an embedded 3-view PWA (`Inbox`, `Stream`, `Projects`), and an OCI Helm chart.

## Why Pantheon

Pantheon decouples conversational speed, compiled state, and durable execution:

- **Mouth (Unified Stream + CLI + PWA):** Responsive foreground chat with instant `/in <project>` context mounting, disposable `?` side-forks, real model and tank status, `AG-UI` SSE streaming, and an `ACP` JSON-RPC endpoint.
- **Brain (SQLite or PostgreSQL + pgvector):** Append-only WAL events, typed `claims` (`retain`, `recall`, `reflect`), a Beads-style `tasks` dependency graph, and a sleep-time compiler producing cache-stable Context Packets under 12,000 tokens.
- **Universal Code Mode + RLM:** Embedded QuickJS-WASM isolate on `wazero` exposing exactly two tools (`discover_apis`, `execute_code`) with host bridges for `mcp.<server>.<tool>(args)`, `llm.query`, parallel `llm.map`, `artifacts.read/write` (4 KiB inline cap with `artifact://` overflow), `recipes.*`, and `pantheon.*`.
- **Subscription Parity without OAuth Proxying:** Exposes `pantheon-codemode` as an internal MCP server so `api` (OpenAI-compatible / `agentgateway`), `acp` (official CLIs over `coder/acp-go-sdk`), and `pi-rpc` (`pi --mode rpc --no-builtin-tools --no-session`) share identical capabilities.
- **Durable Hands (Restate + Isolated Workers):** Every multi-step build, verification sensor loop, and human decision gate runs inside `Restate` (`ProjectObject`, `RunWorkflow`, `HumanGateWorkflow`, `MomentumScheduler`) with hardened `k8s-job` or `openshell` worker sandboxes and a deterministic 3-strike loop breaker.

## Quickstart with Helm

Install the OCI Helm chart with defaults (`sqlite`, bundled `Restate`, `k8s-job` workers):

```bash
helm install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 0.1.0 \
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

## CLI Usage

Download the `pantheon` binary for `darwin/arm64`, `linux/amd64`, or `linux/arm64` from GitHub Releases and configure:

```bash
export PANTHEON_URL="https://pantheon.example.com"
export PANTHEON_TOKEN="your-operator-token"

pantheon status
pantheon spark --title todo-demo "Build a Go and SQLite todo app with unit tests"
pantheon inbox
pantheon decide 1 build
pantheon in todo-demo
pantheon fork "What is the current cluster Flux status?"
```

## Documentation

- [Architecture](docs/architecture.md)
- [Quickstart and Configuration](docs/quickstart.md)
- [Repository Rules](AGENTS.md)

## License

Apache-2.0. See [LICENSE](LICENSE).
