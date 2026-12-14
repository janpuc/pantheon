# Pantheon Architecture

## Control Plane (`cmd/pantheond`)

A single static Go binary serves:

- HTTP API (`/api/v1/*`) and embedded 3-view PWA (`/`)
- `AG-UI` SSE stream (`/api/v1/agui/stream`) for real-time updates
- `ACP` JSON-RPC endpoint (`/api/v1/acp` and `/api/v1/acp/ws`)
- Internal `pantheon-codemode` StreamableHTTP MCP server (`/mcp`)
- Prometheus metrics (`/metrics`), `/healthz`, and `/readyz`
- `Restate` HTTP/2 (`h2c`) service endpoint (`:9080`) with automatic self-registration
- Pure-Go Web Push (`RFC 8291` / `RFC 8292`) with auto-generated persistent P-256 VAPID keys and `/sw.js` service worker
- Sandboxed static preview proxy (`/preview/<run-id>/`) with strict CSP headers

## Storage (`internal/brain`)

Dual-driver SQL store supporting SQLite (`modernc.org/sqlite`, default for zero-prerequisite installs) and PostgreSQL (`pgx/v5` + `pgvector` + `tsvector` GIN indexes).

Core tables: `projects`, `tasks`, `task_edges`, `events`, `claims`, `compiled_contexts`, `runs`, `artifacts`, `recipes`, `tanks`, and `evaluations`.

Prompt requests follow a fixed cache-stable order:
1. Static Pantheon doctrine and the 2-tool Code Mode schema
2. Frozen `compiled_contexts.packet_markdown` updated only on idle or explicit compile boundaries
3. Append-only recent turns with inline tool outputs capped at 4 KiB

## Universal Code Mode and RLM (`internal/codemode`)

Scripts run inside a fresh QuickJS-WASM isolate on `wazero` (`github.com/fastschema/qjs`) with a 64 MiB memory ceiling, wall timeout, and zero direct host filesystem or network access.

Injected host bridge globals:
- `mcp.call(server, tool, args)` and `mcp.<server>.<tool>(args)` routed through `agentgateway`
- `llm.query(prompt, text, role)` and parallel `llm.map(items, prompt, opts)`
- `artifacts.read(id, offset, limit)` and `artifacts.write(content, mime)`
- `recipes.<name>(args)` for approved deterministic scripts
- `pantheon.readState(project)`, `pantheon.proposeClaim(claim)`, and `pantheon.emitCard(card)`

## Durable Workflows and Workers (`internal/workflow`, `internal/runtime`)

Restate binds four durable services:
- `ProjectObject`: single-writer Virtual Object per `project_id`
- `RunWorkflow`: step-journaled worker build and verification sensor loop with a 3-strike loop breaker
- `HumanGateWorkflow`: zero-RAM durable promise suspended until resolved in PWA or CLI
- `MomentumScheduler`: Spark-to-Prototype spike generator and 7-day Decay Guard

Pluggable `WorkerRuntime` supports:
- `k8s-job`: hardened non-root Kubernetes Jobs with `readOnlyRootFilesystem: true`, dropped Linux capabilities, and `emptyDir` workspace
- `openshell`: gRPC client built on `github.com/ai-openshell/sdk-go`
