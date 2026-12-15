# Architecture

Pantheon is designed as a lean, single-binary control plane (`pantheond`) paired with optional Kubernetes-native durability and execution components. Every piece plays one clear physical role inside your cluster.

## Brain, Mouth, and Hands

- **The Brain (`pantheond`, Memory, Durable state):** Remembers every project across sessions with hybrid vector and full-text recall, journals every workflow step in Restate, and routes each role to the right model under one declarative policy.
- **The Mouth (`Stream`, `Inbox`, TUI, Mobile PWA):** Gives you one calm voice across phone, browser, and terminal. Surfaces live step rails, ephemeral side-peeks, inline completions, and push alerts only when a decision waits on you.
- **The Hands (`k8s-job` workers, Code Mode, Subscriptions):** Executes real work inside isolated non-root containers and a 64 MiB QuickJS-WASM sandbox, runs checks automatically, breaks stuck loops, previews live apps, and ships clean pull requests.

Live execution loop:

```text
Mouth (Stream, Inbox, TUI) -> Brain (Policy, Memory, Restate) -> Hands (Code Mode, k8s-job Workers) -> Inbox (Human Gate & Ship PR)
```

## System Topology

```text
+-------------------------------------------------------------------+
| Clients                                                           |
|  - Mobile / Desktop PWA (embedded in pantheond, AG-UI SSE + Push) |
|  - Terminal TUI & OpenAPI CLI (pantheon binary, OSC 52 / 7501)    |
+---------------------------------+---------------------------------+
                                  | HTTPS (Bearer token or OIDC)
                                  v
+-------------------------------------------------------------------+
| pantheond Control Plane (single static Go binary)                 |
|  - HTTP + OpenAPI 3.1 API (:8080) & embedded PWA static assets    |
|  - 5-Role Model Router + Quota-Aware Policy + Personal Scoreboard |
|  - Universal 2-Tool Code Mode (64 MiB wazero QuickJS-WASM)        |
|  - Hybrid Brain Store (SQLite FTS5 or Postgres pgvector+tsvector) |
|  - Restate Workflow Service (:9080) for RunWorkflow & Watch       |
+----+--------------------+---------------------+-------------------+
     |                    |                     |
     | OpenAI / MCP       | Internal HTTP       | Kubernetes Jobs API
     v                    v                     v
+------------+   +-------------------+   +--------------------------+
| LLM & MCP  |   | pantheon-sub-     |   | Ephemeral Worker Jobs    |
| Gateway    |   | runner (optional) |   | (non-root uid=1000)      |
|            |   | - pi / claude /   |   | - mise 3-tier tooling    |
| - API LLMs |   |   codex / agy     |   | - git clone + patch      |
| - Local    |   | - 1Gi auth PVC    |   | - auto-sensors + diff    |
|   micro    |   | - quota probes    |   | - optional 5Gi cache PVC |
| - MCP      |   +-------------------+   +--------------------------+
+------------+
     |
     v
+-----------------------------+     +-------------------------------+
| PostgreSQL 16+ (pgvector)   |     | Restate Server (1.8.1)        |
| - projects, runs, steps     |     | - Step journaling & replay    |
| - inbox_cards, stream_msgs  |     | - Virtual Object single-writer|
| - claims (vector + tsvector)|     | - Durable timers (Watch/Wake) |
| - usage, policies, push     |     | - Human Gate awakeables       |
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
3. Each workflow step runs inside `restate.Run(...)` so replays after pod restarts are 100% deterministic:
   - **Plan and route**: resolves the `code` role (failing over across included pools when usage crosses `90%`).
   - **Provision worker**: creates a hardened non-root Kubernetes Job (`pantheon-worker`) with ephemeral emptyDir workspace and optional shared `mise` tool cache PVC.
   - **Generate, test, and iterate**: applies changes, runs auto-detected language sensors (`go test`, `npm test`, `pytest`, `cargo test`, `ruff`, `tsc`), records every step to the vertical Step Rail, and injects any live human Steer messages between turns.
   - **Loop-Breaker**: if checks fail twice consecutively on the same error class, escalates automatically to the `deep` role with maximum reasoning effort. After three failed strikes, stops safely and emits an Inbox card explaining the blocker.
   - **Human Gate**: bundles the verified diff, files, and sensor logs into an artifact, sends an RFC 8291 Web Push notification, and suspends at `0 B` worker RAM until you decide in Inbox.

## Storage Schema (SQLite vs PostgreSQL)

Pantheon runs an idempotent schema migration on startup and supports two database backends through one unified store interface (`internal/brain/`):

| Capability | SQLite (`driver: sqlite`) | PostgreSQL (`driver: postgres`) |
| --- | --- | --- |
| Target environment | Local laptop, single-node dev | Production Kubernetes cluster |
| Full-text search | SQLite FTS5 (`claims_fts`) | Native `tsvector` + GIN index |
| Semantic vector recall | Cosine similarity over stored vectors | `pgvector` embeddings + cross-encoder rerank |
| Concurrency | Single-writer WAL mode | Multi-connection `pgxpool` |
| Backups | Single file copy | CloudNativePG WAL + Kopiur snapshots |

Core tables maintained by `pantheond`:

- `projects`: manifests, attached repo lists, stage, wake condition, compiled resume JSON, and hashed `AGENTS.md` / `SKILL.md` metadata.
- `claims`: durable Brain memories scoped to `global` or `project:<id>` with layer (`decision`, `constraint`, `world_fact`, `experience`), `embedding` (`bytea` / vector), `tsvector`, and provenance references.
- `runs`, `run_steps`, `run_steers`: durable run state, model and route reason, token and cost totals, per-step Step Rail telemetry, and mid-run steer log.
- `inbox_cards`: structured Decision Cards, sensor outputs, audit verdicts, artifact references, and shipped PR URLs.
- `stream_messages`: ordered conversation history per scope (`global` or project ID) supporting deterministic Undo.
- `artifacts`: uploaded files and verified worker bundles (metadata in DB, payload bytes on persistent `/data/artifacts`).
- `role_policies`, `usage_ledger`, `scoreboard_events`: runtime policy overrides, spend vs savings accounting, and per-model telemetry.
- `push_subscriptions`, `kv_meta`: Web Push endpoints and auto-generated VAPID keys.

## AG-UI SSE Event Model

Pantheon exposes two SSE channels for real-time updates without polling:

1. **Per-turn Stream SSE (`POST /api/v1/stream/chat`)**: emits `start`, `delta` (incremental text chunks), `tool_start`, `tool_end` (duration, output preview, sub-call counts), and `done` (`ttft_ms`, `duration_ms`, `tokens_per_sec`, `input_tokens`, `output_tokens`, `cached_tokens`, `cost_usd`, `saved_usd`, `work_role`, `model`, `route_reason`).
2. **Global Workspace SSE (`GET /api/v1/events`)**: broadcasts live state transitions to all connected PWA tabs and TUI sessions, including `inbox_updated`, `run_started`, `run_step`, `run_completed`, `project_updated`, and `quotas_updated`. Clients reconnect automatically with exponential backoff and reconcile state via `GET /api/v1/status`.

---

## Sample AG-UI SSE Wire Payloads

Clients consuming `POST /api/v1/stream/chat` with `Accept: text/event-stream` receive structured JSON frames:

```text
data: {"type":"start","work_role":"chat","model":"sub/claude/claude-sonnet","route_reason":"pinned"}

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

## Prometheus Observability Endpoints

When `serviceMonitor.enabled=true`, Pantheon exposes `/metrics` on port `8080` with `ServiceMonitor` labels scoped strictly to the control plane component (excluding Restate and sub-runner pods):

- `pantheon_http_requests_total`: HTTP request counter by route and status class.
- `pantheon_runs_total`: durable worker runs by terminal status (`succeeded`, `failed`, `cancelled`).
- `pantheon_inbox_cards_open`: current count of Inbox cards waiting for human review.
- `pantheon_llm_tokens_total`: token counters split by direction (`input`, `cached`, `output`) and model.
- `pantheon_codemode_executions_total`: QuickJS-WASM sandbox invocation count and outcome.
- `pantheon_tank_remaining_pct`, `pantheon_tank_reset_timestamp_seconds`, `pantheon_quota_probe_ok`: live subscription and flat-rate pool telemetry.

## The Forge (Post-PR Change Graph and Native Origin)

Pantheon replaces pull-request ceremony with **The Forge**, a native Jujutsu (`jj`) and Git change graph built directly into `pantheond`:

1. **Built-in Space Git Origin:** creating a Space automatically initializes a bare Git repository under `<dataDir>/repos/<space>.git` with a seeded `main` branch. `pantheond` serves authenticated Git Smart HTTP at `/git/<space>.git/...` (supporting both Bearer tokens and HTTP Basic auth) and non-PTY SSH Git exec (`git-upload-pack` and `git-receive-pack`) over the embedded Wish SSH server alongside interactive PTY TUI sessions. Optional bidirectional remote mirroring pushes `main` to `repo_url` on Land whenever configured.
2. **Living Change Graph and Atomic Land / Undo:** every worker run creates a linked `forging` node in `forge_changes` and emits `forge_updated` pulses over PostgreSQL `LISTEN / NOTIFY`. When verified, operators click or press **Land** (`POST /api/v1/forge/changes/{id}/land`) to commit directly onto `main`, recording `pre_land_op_id` and `post_land_op_id` for instant atomic rollback (`POST /api/v1/forge/changes/{id}/undo`).
3. **Structural Code Loop and Zero-Grep SCIP Symbol Index:** worker containers bundle `jj` (Jujutsu), `ast-grep` (`sg`), and `difftastic` (`difft`). Each change computes a syntax-aware structural diff and `behavior_changed` flag (distinguishing real logic edits from formatting-only churn). Every Land refreshes `space_symbols` using SCIP JSON and built-in Go AST plus multi-language extractors, hydrating relevant definitions and callers directly into Stream and worker turn pre-flight context in under 30ms.
4. **Portable Previews:** `/preview/<change-id>/` serves sandboxed static previews directly from `pantheond` with zero external ingress lock-in, automatically expiring after 15 minutes or immediately on Land or Abandon.

## Sub-100ms Modular Cluster Runtime and Kernel Shield

Pantheon decouples worker startup latency, language toolchains, container builds, and kernel confinement into clean, opt-in Kubernetes-native layers:

1. **Sub-100ms `agent-sandbox` WarmPool Driver (`PANTHEON_WORKER_DRIVER=agent-sandbox`):** claims pre-warmed worker pods from a `kubernetes-sigs/agent-sandbox` `SandboxWarmPool` (`extensions.agents.x-k8s.io/v1beta1`) via `SandboxClaim` with `shutdownPolicy: Delete`, falling back transparently to `k8s-job` whenever the CRDs are not installed on a cluster.
2. **Modular OCI Toolchains via Kubernetes `ImageVolume` (KEP-4639):** attaches OCI image volumes read-only at `/opt/tc/<name>` across both `agent-sandbox` and `k8s-job` workers (global `worker.imageVolumes` or per-Space `manifest.toolchains`) and prepends `/opt/tc/<name>/bin` to `PATH`.
3. **Rootless BuildKit Shared Cluster Cache:** optional rootless `moby/buildkit` Deployment + Service (`buildkit.enabled: true`) exposed via `BUILDKIT_HOST` to workers bundled with `buildctl` and checked automatically by `pantheon doctor`.
4. **Linux Landlock LSM + Live Kernel X-Ray:** worker commands execute inside `pantheon-landlock` (pure-Go Linux Landlock ABI v1 to v6 self-confinement allowing read-only system roots and read-write `/workspace` + `/tmp` while blocking `~/.ssh` and `/var/run/secrets` at the kernel level). Every process, file write, outbound target, and blocked operation streams into `forge_xray_events` (from worker telemetry plus optional Cilium Tetragon ingestion) and renders live in the TUI and PWA Forge `X-Ray` inspector (`GET /api/v1/forge/changes/{id}/xray`).
