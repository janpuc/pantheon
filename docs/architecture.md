# Architecture

Pantheon is designed as a lean, single-binary control plane (`pantheond`) paired with optional Kubernetes-native durability and execution components. Every piece plays one clear physical role inside your cluster.

## Brain, Mouth, and Hands

- **The Brain (`pantheond`, Memory, Durable state):** Remembers every project across sessions with RRF hybrid search (`pgvector` HNSW or `pgvectorscale` DiskANN plus `ParadeDB` BM25, `pg_trgm`, or full-text recall), journals every workflow step in Restate, and routes each role to the right model under one declarative policy.
- **The Mouth (`Stream`, `The Forge`, TUI, Embedded SSH, Mobile PWA):** Gives you two calm surfaces across phone, browser, and terminal. Delivers 0ms offline-first IndexedDB PWA sync, PostgreSQL `LISTEN / NOTIFY` realtime pulses, modern terminal protocols (`DEC 2026`, `OSC 9;4`, `OSC 99`, Kitty Graphics), and WebAuthn `PRF` Passkeys.
- **The Hands (`SandboxWarmPool`, `k8s-job` workers, Code Mode, Landlock):** Claims pre-warmed sandboxes in roughly 0.3 to 0.9 seconds with modular Kubernetes `ImageVolume` toolchains and Linux `Landlock` LSM confinement, executes QuickJS-WASM Code Mode, runs sensors automatically, breaks stuck loops, and lands verified changes directly in The Forge.

Live execution loop:

```text
Mouth (Stream, The Forge, TUI, SSH) -> Brain (Policy, RRF Memory, Restate) -> Hands (WarmPool, Landlock, Code Mode) -> The Forge (Land, Undo, Freeze, Fork)
```

## System Topology

```text
+-------------------------------------------------------------------+
| Clients                                                           |
|  - 0ms Offline-First PWA (IndexedDB + ETag sync + WebAuthn PRF)   |
|  - Terminal TUI & OpenAPI CLI (DEC 2026 / OSC 9;4 / OSC 99)       |
|  - Zero-Install Wish SSH TUI & Native Git Origin (port 2222)      |
+---------------------------------+---------------------------------+
                                  | HTTPS / HTTP/3 QUIC / tsnet
                                  v
+-------------------------------------------------------------------+
| pantheond Control Plane (single static Go binary)                 |
|  - HTTP + OpenAPI 3.1 API (:8080), /git/<space>.git, /api/v1/blobs|
|  - PostgreSQL LISTEN / NOTIFY Realtime Bus (/api/v1/realtime)     |
|  - 4-Tier Model Router + Quota-Aware Policy + Personal Scoreboard |
|  - Universal 2-Tool Code Mode (64 MiB wazero QuickJS-WASM)        |
|  - RRF Hybrid Brain (pgvector / vectorscale + BM25 / pg_trgm)     |
|  - Restate Workflow Service (:9080) for RunWorkflow & Watch       |
+----+--------------------+---------------------+-------------------+
     |                    |                     |
     | OpenAI / MCP       | Internal HTTP       | WarmPool / K8s Jobs
     v                    v                     v
+------------+   +-------------------+   +--------------------------+
| LLM & MCP  |   | pantheon-sub-     |   | Isolated Worker Sandboxes|
| Gateway    |   | runner (optional) |   | (non-root + Landlock LSM)|
|            |   | - pi / claude /   |   | - ImageVolume toolchains |
| - API LLMs |   |   codex / agy     |   | - jj + ast-grep + difft  |
| - Local    |   | - 1Gi auth PVC    |   | - CRIU Freeze / Fork     |
|   micro    |   | - quota probes    |   | - optional BuildKit cache|
| - MCP      |   +-------------------+   +--------------------------+
+------------+
     |
     v
+-----------------------------+     +-------------------------------+
| PostgreSQL 16+ (pgvector)   |     | Restate Server (1.8.1)        |
| - projects, runs, steps     |     | - Step journaling & replay    |
| - forge_changes, xray       |     | - Virtual Object single-writer|
| - claims (RRF vector+BM25)  |     | - Durable timers (Watch/Wake) |
| - passkeys, blobs, sync     |     | - Human Gate awakeables       |
+-----------------------------+     +-------------------------------+
```

## Control Plane (`pantheond`)

`pantheond` is compiled with `CGO_ENABLED=0` into a distroless non-root container image. It serves two ports:

- **`:8080` (Public API and PWA)**: serves the embedded React PWA from `web/dist`, the OpenAPI 3.1.0 specification (`/api/v1/openapi.json`), REST endpoints, AG-UI SSE event streams, authenticated `/preview/{run_id}/` artifact previews, and `/metrics` for Prometheus scraping.
- **`:9080` (Internal Restate Service)**: exposes the HTTP/2 Restate SDK handlers (`RunWorkflow`, `WatchWorkflow`, and project coordinator Virtual Objects) to the in-cluster `pantheon-restate` service. This port is never exposed outside the cluster.

## Interactive Stream vs Durable `RunWorkflow` Data Flow

Pantheon uses two distinct execution paths depending on whether work is interactive or asynchronous.

### Interactive Stream Path (Low Latency)

1. Client sends `POST /api/v1/stream/chat` with `Accept: text/event-stream` (or `stream: true`).
2. `pantheond` resolves the `chat` role policy (strictly pinned, never silently swapped), compiles the active project context packet and `AGENTS.md` / `SKILL.md` index, and calls the target model adapter (gateway HTTP or `pantheon-sub-runner`).
3. If the model invokes `discover_apis` or `execute_code`, `pantheond` executes the generated JavaScript inside a fresh 64 MiB `wazero` QuickJS-WASM isolate, bridging authorized `mcp.*`, `pantheon.*`, and `llm.*` calls.
4. Tokens, tool starts, tool outputs, and final telemetry (`ttft_ms`, `tokens_per_sec`, token counts, spend or savings) stream live over SSE.
5. Upon completion, turns are stored in Postgres or SQLite and background Brain retention extracts durable facts asynchronously without delaying the reply.

### Durable `RunWorkflow` Path (Crash-Safe Background Builds)

1. A build starts from Stream, `pantheon spark --build`, `POST /api/v1/runs`, Watch and Wake, or a Best-of-2 race.
2. `pantheond` invokes `RunWorkflow` through Restate Ingress (`:8080` on `pantheon-restate`). Restate acquires the project's single-writer lock and journals every step.
3. Each workflow step runs inside `restate.Run` so replays after pod restarts are 100% deterministic:
   - **Plan and route**: resolves the `code` role (failing over across included pools when usage crosses `90%`).
   - **Provision worker**: creates a hardened non-root Kubernetes Job (`pantheon-worker`) with ephemeral emptyDir workspace and optional shared `mise` tool cache PVC.
   - **Generate, test, and iterate**: applies changes, runs auto-detected language sensors (`go test`, `npm test`, `pytest`, `cargo test`, `ruff`, `tsc`), records every step to the vertical Step Rail, and injects any live human Steer messages between turns.
   - **Loop-Breaker**: if checks fail twice consecutively on the same error class, rotates to the next workhorse model of another family. After three failed strikes, stops safely and turns the change into a change that needs you, so you can approve an explicit Frontier pass or retry it.
   - **Decision gate**: bundles the verified diff, files, and sensor logs into an artifact, sends an RFC 8291 Web Push notification, and suspends at `0 B` worker RAM until you answer in The Forge.

## Storage Schema (SQLite vs PostgreSQL)

Pantheon runs an idempotent schema migration on startup and supports two database backends through one unified store interface (`internal/brain/`):

| Capability | SQLite (`driver: sqlite`) | PostgreSQL (`driver: postgres`) |
| --- | --- | --- |
| Target environment | Local laptop, single-node dev | Production Kubernetes cluster |
| Full-text search | SQLite FTS5 (`claims_fts`) | `ParadeDB` BM25, `pg_trgm`, or native `tsvector` + GIN |
| Semantic vector recall | Cosine similarity over stored vectors | `pgvector` HNSW or `pgvectorscale` DiskANN + RRF + rerank |
| Concurrency | Single-writer WAL mode | Multi-connection `pgxpool` |
| Backups | Single file copy | CloudNativePG WAL + Kopiur snapshots |

Core tables maintained by `pantheond`:

- `projects`: manifests, attached repo lists, stage, wake condition, compiled resume JSON, and hashed `AGENTS.md` / `SKILL.md` metadata.
- `claims`: durable Brain memories scoped to `global` or `project:<id>` with layer (`decision`, `constraint`, `world_fact`, `experience`), `embedding` (`bytea` / vector), `tsvector`, and provenance references.
- `runs`, `run_steps`, `run_steers`: durable run state, model and route reason, token and cost totals, per-step Step Rail telemetry, and mid-run steer log.
- `tasks`: legacy decision cards of the older Inbox API, with sensor outputs, audit verdicts, artifact references, and shipped pull request URLs. The product surface is `forge_changes`.
- `stream_messages`: ordered conversation history per scope (`global` or project ID) supporting deterministic Undo.
- `artifacts`: uploaded files and verified worker bundles (metadata in DB, payload bytes on persistent `/data/artifacts` or content-addressed `/data/blobs`).
- `passkey_credentials`: registered WebAuthn `ES256` and `RS256` Passkey credentials with `prf_supported` flags for client-side E2EE key derivation.
- `forge_changes`, `forge_xray_events`, `space_symbols`: living `jj` Change Graph nodes, CRIU and workspace checkpoint digests, live Landlock and Tetragon kernel telemetry, and SCIP code symbols.
- `role_policies`, `usage_ledger`, `scoreboard_events`: runtime policy overrides, spend vs savings accounting, and per-model telemetry.
- `push_subscriptions`, `kv_meta`: Web Push endpoints and auto-generated VAPID keys.

## AG-UI SSE Event Model

Pantheon exposes two SSE channels for real-time updates without polling:

1. **Per-turn Stream SSE (`POST /api/v1/stream/chat`)**: emits `start`, `delta` (incremental text chunks), `tool_start`, `tool_end` (duration, output preview, sub-call counts), and `done` (`ttft_ms`, `duration_ms`, `tokens_per_sec`, `input_tokens`, `output_tokens`, `cached_tokens`, `cost_usd`, `saved_usd`, `work_role`, `model`, `route_reason`).
2. **Global Workspace SSE (`GET /api/v1/events`)**: broadcasts live state transitions to all connected PWA tabs and TUI sessions, including `forge_updated`, `run_started`, `run_step`, `run_completed`, `project_updated`, and `quotas_updated`. The legacy decision card pulse is still published as `inbox_updated`. Clients reconnect automatically with exponential backoff and reconcile state via `GET /api/v1/status`.

---

## Sample AG-UI SSE Wire Payloads

Clients consuming `POST /api/v1/stream/chat` with `Accept: text/event-stream` receive structured JSON frames:

```text
data: {"type":"start","work_role":"chat","model":"sub/claude/<model>","route_reason":"pinned"}

data: {"type":"tool_start","tool":"execute_code","code":"const ks = mcp.call(\"flux\",\"get_kustomization\",{namespace:\"staging\",name:\"payments-api\"}); return ks;"}

data: {"type":"tool_end","tool":"execute_code","duration_ms":385,"output_preview":"{\"ready\":false,\"reason\":\"HealthCheckFailed\"}"}

data: {"type":"delta","text":"The staging rollout paused on HealthCheckFailed because REDIS_URL is unset."}

data: {"type":"done","ttft_ms":410,"duration_ms":1920,"tokens_per_sec":84.2,"input_tokens":1420,"cached_tokens":980,"output_tokens":162,"cost_usd":0,"saved_usd":0.0041}
```

## Resource Footprint and Scaling Profile

Pantheon is engineered to run comfortably on small self-hosted or edge Kubernetes nodes alongside full workloads:

| Component | Typical Steady RAM | Scaling Model |
| --- | --- | --- |
| `pantheond` control plane | `65 MiB` to `120 MiB` | Single active replica (stateless HTTP + Restate handler) |
| `pantheon-restate` server | `130 MiB` to `180 MiB` | Single-node StatefulSet (`publishNotReadyAddresses: true`) |
| `pantheon-sub-runner` (optional) | `15 MiB` idle, spikes during CLI turns | Single Deployment mounted on `1Gi` persistent auth PVC |
| `pantheon-worker` Job | Ephemeral (`0 B` when idle) | Bounded by `worker.maxConcurrentRuns` (default `4`) |

## 4-Tier Model Routing Policy

Pantheon routes every turn and background job through a declarative model hierarchy so everyday speed, coding throughput, and frontier reasoning stay cleanly separated. Every configured model carries one of four tiers:

| Model tier | Meaning | Typical use |
| --- | --- | --- |
| `frontier` | The strongest models. They are never picked silently | Explicit `/deep` answers, an explicit model choice, and a decision you approve in the Forge |
| `workhorse` | The daily drivers of chat, code and review | Interactive work and background builds |
| `fast` | Cheap and quick models for bulk work | Build briefs, parallel sub-queries, titles, and memory compaction |
| `micro` | Tiny local or remote models for micro tasks | Inline ghost text, short slugs, command classification |

Five work roles decide what a call is for: `chat`, `code`, `fast`, `deep` and `review`. A sixth helper role, `microTask`, serves the micro tier only. `roles.escalateToFrontier` decides whether a build may reach the `frontier` tier on its own (`gate`, the default, `never`, or `auto`). See [routing-and-quotas.md](routing-and-quotas.md).

## Full-Stack Observability (Logs, Traces, Metrics, and Grafana)

Pantheon ships unified structured logging, W3C distributed tracing, Prometheus metrics, and a built-in Grafana dashboard out of the box:

- **Structured JSON Logs:** `pantheond`, `pantheon-sub-runner`, and `SandboxWarmPool` / `k8s-job` workers emit structured JSON logs tagged with `trace_id`, `span_id`, `run_id`, `change_id`, and `space_id` for zero-friction log correlation.
- **W3C `traceparent` Distributed Tracing:** every HTTP request, Restate workflow step, `pantheon-sub-runner` invocation, and worker sandbox call propagates standard W3C `traceparent` headers. Query stored traces directly through `GET /api/v1/traces/{trace_id}` and `GET /api/v1/runs/{id}/trace` (retention configured by `telemetry.traceRetentionDays`, default `7`), and optionally export spans to any OTLP collector by setting `OTEL_EXPORTER_OTLP_ENDPOINT` (`telemetry.otlpEndpoint`).
- **Prometheus `/metrics` and `ServiceMonitor`:** when `serviceMonitor.enabled=true`, Pantheon scrapes `/metrics` on `pantheond` (`:8080`, `app.kubernetes.io/component: server`) and automatically provisions a second `ServiceMonitor` for `pantheon-sub-runner` (`:9090`, `app.kubernetes.io/component: sub-runner`) whenever `subscriptionRunner.enabled=true`.
- **Built-In Grafana Dashboard (`grafanaDashboard.enabled=true`):** deploys a `ConfigMap` (`<release>-dashboard`) and a `grafana.integreatly.org/v1beta1` `GrafanaDashboard` (`Pantheon AI Workspace`) visualizing five rows of production telemetry:
  - Overview KPIs: `pantheon_worker_runs_active`, `pantheon_realtime_subscribers`, `pantheon_codemode_pool_ready`, `pantheon_forge_changes_total`, and HTTP 5xx error rate.
  - Turns and Latency: `pantheon_turn_duration_seconds`, `pantheon_turn_ttft_seconds`, and `pantheon_turns_total` by role and status.
  - Tokens and Quota Pools: `pantheon_tokens_total` (rate and prompt cache hit ratio) and `pantheon_quota_pool_remaining_pct`.
  - Runs, Sandboxes, and Forge: `pantheon_sandbox_claim_duration_seconds`, `pantheon_worker_runs_total`, `pantheon_forge_land_duration_seconds`, and `pantheon_codemode_exec_duration_seconds`.
  - HTTP and Pod Resources: `pantheon_http_request_duration_seconds`, `pantheon_http_requests_total`, and pod CPU and memory working set.

## The Forge (Change Graph and Native Origin)

Pantheon replaces pull-request ceremony with **The Forge**, a native Jujutsu (`jj`) and Git change graph built directly into `pantheond`:

1. **Built-in Space Git Origin:** creating a Space automatically initializes a bare Git repository under `<dataDir>/repos/<space>.git` with a seeded `main` branch. `pantheond` serves authenticated Git Smart HTTP at `/git/<space>.git` (supporting both Bearer tokens and HTTP Basic auth) and non-PTY SSH Git exec (`git-upload-pack` and `git-receive-pack`) over the embedded Wish SSH server alongside interactive PTY TUI sessions. Optional bidirectional remote mirroring pushes `main` to `repo_url` on Land whenever configured.
2. **Living Change Graph, Inspector Tabs, and Atomic Land / Undo:** every worker run creates a linked `forging` node in `forge_changes` and emits `forge_updated` pulses over PostgreSQL `LISTEN / NOTIFY`. The Forge inspector separates review into `Diff` (AST via `difftastic` or Raw), `Steps` (live Step Rail with queued and immediate steering), and `X-Ray` (kernel telemetry) tabs. Operators can Land (`POST /api/v1/forge/changes/{id}/land`), roll back atomically via Undo (`POST /api/v1/forge/changes/{id}/undo`), Fork, Freeze, Export to a safe directory, or copy the Space `git clone` command.
3. **Structural Code Loop and Zero-Grep SCIP Symbol Index:** worker containers bundle `jj` (Jujutsu), `ast-grep` (`sg`), and `difftastic` (`difft`). Each change computes a syntax-aware structural diff and `behavior_changed` flag (distinguishing real logic edits from formatting-only churn). Every Land refreshes `space_symbols` using SCIP JSON and built-in Go AST plus multi-language extractors, hydrating relevant definitions and callers directly into Stream and worker turn pre-flight context in under 30ms.
4. **Portable Previews:** `/preview/<change-id>/` serves sandboxed static previews directly from `pantheond` with zero external ingress lock-in, automatically expiring after 15 minutes or immediately on Land or Abandon.

## Modular Cluster Runtime and Kernel Shield

Pantheon decouples worker startup latency, language toolchains, container builds, and kernel confinement into clean, opt-in Kubernetes-native layers:

1. **Warm pool driver (`PANTHEON_WORKER_DRIVER=agent-sandbox`):** claims pre-warmed worker pods from a `kubernetes-sigs/agent-sandbox` `SandboxWarmPool` (`extensions.agents.x-k8s.io/v1beta1`) via `SandboxClaim` with `shutdownPolicy: Delete`, falling back transparently to `k8s-job` whenever the CRDs are not installed on a cluster. A claim takes roughly 0.3 to 0.9 seconds.
2. **Modular OCI Toolchains via Kubernetes `ImageVolume` (KEP-4639):** attaches OCI image volumes read-only at `/opt/tc/<name>` across both `agent-sandbox` and `k8s-job` workers (global `worker.imageVolumes` or per-Space `manifest.toolchains`) and prepends `/opt/tc/<name>/bin` to `PATH`.
3. **Rootless BuildKit Shared Cluster Cache:** optional rootless `moby/buildkit` Deployment + Service (`buildkit.enabled: true`) exposed via `BUILDKIT_HOST` to workers bundled with `buildctl` and checked automatically by `pantheon doctor`.
4. **Linux Landlock LSM + Live Kernel X-Ray:** worker commands execute inside `pantheon-landlock` (pure-Go Linux Landlock ABI v1 to v6 self-confinement allowing read-only system roots and read-write `/workspace` + `/tmp` while blocking `~/.ssh` and `/var/run/secrets` at the kernel level). Every process, file write, outbound target, and blocked operation streams into `forge_xray_events` (from worker telemetry plus optional Cilium Tetragon ingestion) and renders live in the TUI and PWA Forge `X-Ray` inspector (`GET /api/v1/forge/changes/{id}/xray`).

## Zero-Drop Content-Addressed Fabric

Pantheon stores immutable payloads once and streams them reliably across intermittent mobile, laptop, and cluster links:

1. **BLAKE3 Content-Addressed Blobs (`/api/v1/blobs`):** `pantheond` exposes `PUT`, `GET`, and `HEAD` endpoints keyed by hex BLAKE3 digest under `PANTHEON_BLOBS_DIR` (default `/data/blobs`). Artifacts, worker bundles, preview screenshots, and frozen workspace checkpoints deduplicate automatically and verify integrity on read.
2. **Optional `Iroh` P2P Replication:** when `fabric.iroh.enabled=true` (`PANTHEON_IROH_ENDPOINT` and optional `PANTHEON_IROH_NODE_ID`), `pantheond` bridges BLAKE3 blobs to a local or cluster `Iroh` node for resumable peer-to-peer transfers without bottlenecking central ingress.
3. **Optional HTTP/3 QUIC Listener:** enabling `fabric.http3.enabled=true` (`PANTHEON_HTTP3_ADDR`, `PANTHEON_HTTP3_CERT`, `PANTHEON_HTTP3_KEY`, `PANTHEON_HTTP3_ALTSVC_PORT`) serves HTTP/3 over UDP alongside HTTP/1.1 and HTTP/2 and advertises `Alt-Svc` headers for fast connection migration on mobile networks.
4. **Optional Embedded Tailscale `tsnet` Mesh:** enabling `fabric.tsnet.enabled=true` (`PANTHEON_TSNET_HOSTNAME`, `PANTHEON_TSNET_AUTHKEY`, `PANTHEON_TSNET_STATE_DIR`) joins `pantheond` directly to a private tailnet with automatic TLS and zero public port exposure.

## Time-Travel Workspaces (`Freeze`, `Resume`, and `Fork Here`)

Every Forge change supports deterministic workspace suspension and branching without wasting cluster memory:

1. **Freeze (`POST /api/v1/forge/changes/{id}/freeze`):** captures a `CRIU` process checkpoint (when supported by the runtime) together with the current `jj` operation ID and workspace snapshot into the BLAKE3 blob store, then terminates the active worker pod so idle state holds `0 B` of compute RAM. Trigger with `z` in the TUI or the **Freeze** button in the PWA Forge inspector.
2. **Resume (`POST /api/v1/forge/changes/{id}/resume`):** claims a fresh `SandboxWarmPool` pod, hydrates the BLAKE3 checkpoint and `jj` operation state, and continues work seamlessly from the exact stopped point.
3. **Fork Here (`POST /api/v1/forge/changes/{id}/fork`):** creates a parallel sibling node (`◇`) in the Forge Change Graph from any active, frozen, or historical change so you can explore an alternative fix or race two models without touching the original branch. Trigger with `f` in the TUI or **Fork Here** in the PWA.

## Brain RRF Hybrid Search Engine

Pantheon automatically inspects installed PostgreSQL extensions on startup and upgrades memory recall transparently with zero manual schema toggles:

- **Dense vector search:** uses `pgvector` HNSW indexes by default and automatically enables `pgvectorscale` DiskANN (`diskann`) indexing when the extension is present for low-latency million-scale recall.
- **Sparse lexical search:** auto-detects `ParadeDB` (`pg_search`) BM25 scoring first, blends `pg_trgm` trigram similarity for typo and identifier tolerance, and falls back cleanly to PostgreSQL native `tsvector` GIN indexes (or SQLite FTS5 in single-node mode).
- **Reciprocal Rank Fusion (RRF):** merges dense and sparse candidate lists into one calibrated ranking before optional cross-encoder reranking (`brain.rerankUrl`), keeping project decisions, constraints, and code lessons accurate even when queries mix exact symbol names and natural language.

## 0ms Offline-First PWA Sync and WebAuthn `PRF` Passkeys

The embedded React PWA is built to open instantly on flights, trains, and high-latency cellular links:

- **IndexedDB Snapshot + `ETag` Sync:** on boot, the PWA renders immediately from local IndexedDB (`0ms` cold start) while issuing a conditional `GET /api/v1/sync/snapshot` request with `If-None-Match` (`ETag`). Live deltas stream over `/api/v1/realtime` (`LISTEN / NOTIFY`), and deployments running a Rocicorp Zero cache can attach it via `sync.zeroUrl` (`PANTHEON_ZERO_URL`). Offline writes queue locally and reconcile automatically when connectivity returns.
- **WebAuthn `PRF` Passkeys + Client-Side E2EE:** operators can register hardware-backed Passkeys (Touch ID, Face ID, YubiKey) stored in `passkey_credentials`. When the authenticator supports the WebAuthn `PRF` extension, the browser derives a deterministic 256-bit key locally on device for optional client-side end-to-end encryption of sensitive notes and offline IndexedDB payloads without ever transmitting the key to `pantheond`.
