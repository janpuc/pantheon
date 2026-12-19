# Code Mode and Hybrid Brain

Instead of flooding every prompt with dozens of raw MCP tool schemas, Pantheon exposes a single, uniform **Universal 2-Tool Code Mode** interface backed by an embedded QuickJS-WASM sandbox, paired with a hybrid vector and full-text **Brain** that keeps project knowledge compact and current.

## Universal Two-Tool Code Mode

Every model in Pantheon (gateway API models, `pi`, `claude`, `codex`, and `agy`) receives the exact same two tools:

1. **`discover_apis({ query })`**: searches available MCP servers, tools, and Pantheon host helpers on demand and returns compact TypeScript signatures matching the query.
2. **`execute_code({ code })`**: executes a self-contained JavaScript snippet inside a fresh, memory-capped `wazero` QuickJS-WASM sandbox (`64 MiB` linear memory cap, bounded execution timeout, zero direct host filesystem or shell access).

Agents doing work in a Space follow the same idea. They see only `code`, `tools`, `use` and `finish`, a schema that never changes inside a run so the prompt cache holds. `tools` describes the other tools by name or topic, `use` calls one, and inside `code` the read only repository tools (`list_files`, `find_files`, `read_file`, `search`, `spot`, `git_diff`, `read_output`) are the `repo` namespace next to `pantheon`, `mcp`, `web`, `llm` and `artifacts`. `mcp.discover(query)` returns the same declarations as `discover_apis`, and `pantheon.get(path)` reads allowed API paths.

## Spotlight Context Shaping

Long tool outputs (`run`, `read_file`, `search`, `git_diff`, `code`) pass through `internal/spotlight` once on arrival, before entering history, so the shaped text stays immutable and never invalidates the provider prompt cache.

- **Pluggable scorer**: tries an optional `POST /v1/spotlight` attention model (`spotlight.url` / `PANTHEON_SPOTLIGHT_URL`), then the cluster reranker (`brain.rerankUrl`, such as `bge-reranker-v2-m3`), and falls back to an in-memory BM25 plus structural scorer.
- **Lossless folding**: cold line ranges fold to a `[spotlight: N lines folded]` marker naming the exact `read_file` or `read_output` range to recover them, while peak lines, surrounding context and error or failure anchors stay visible. Runs of lines already shown in earlier turns collapse automatically.
- **Semantic find and spot**: `find_files` (`repo.find_files`) ranks repository paths in one pass with no index, and `spot` (`repo.spot` and `pantheon spot --query "<q>" [file]`) highlights matching lines in place.
- **Cold-resume verbatim compaction**: when a chat thread resumes after more than 5 minutes idle and exceeds 12 messages, earlier turns are scored against the new message and kept verbatim in chronological order while cold detours drop. Active warm sessions are never compacted so prefix caching keeps hitting.

### Why Two Tools Instead of 60 Raw MCP Schemas

- **Prompt budget stays tiny**: tool definitions stay constant even if your MCP gateway exposes 100+ tools across Kubernetes, Prometheus, Flux, logs, and issue trackers.
- **Multi-step fan-out in one turn**: the model can query Flux status, fetch Prometheus error rates, filter 500 log lines, and return a compact 4-field JSON object in one `execute_code` step instead of burning 8 back-and-forth LLM turns.
- **Strict sandbox boundary**: scripts can only talk to explicitly bridged host functions. Private IP addresses and cluster-internal metadata endpoints are blocked by default on `pantheon.webFetch`.

### Built-In Sandbox Host Bridges

Inside `execute_code`, scripts have access to four namespaces:

#### 1. `mcp` (Remote MCP Gateway)

```js
const ks = mcp.call("flux", "get_kustomization", {
  namespace: "staging",
  name: "payments-api",
});
```

Only servers listed in `gateway.mcpRoutes` are reachable through `mcp.call`.

#### 2. `llm` (Recursive Language Model Sub-Calls)

Run cheap, bounded sub-queries or parallel fan-outs routed through the `fast` role without stuffing huge logs into the main context window:

```js
// Single sub-query
const summary = llm.query("Extract root cause error lines", rawLogChunk, "fast");

// Parallel map across chunks with bounded concurrency
const findings = llm.map(logChunks, "Return JSON {error, service} or null", {
  role: "fast",
  concurrency: 4,
});
```

#### 3. `pantheon` (Workspace, Brain, Skills, Artifacts, and Web)

| Helper | Description |
| --- | --- |
| `pantheon.readState(projectId)` | Read project manifest, resume, tasks, and recent runs |
| `pantheon.proposeClaim(obj)` | Propose a durable Brain claim (`scope`, `layer`, `statement`) |
| `pantheon.emitCard(obj)` | Emit a structured decision card for the older card API |
| `pantheon.listProjects()` | List all workspace projects and their stages |
| `pantheon.readProjectResume(projectId)` | Read another project's concise "Where we left off" resume |
| `pantheon.recallAcrossProjects(query, limit)` | Search Brain claims across all projects |
| `pantheon.readSkill(name)` | Lazy-load a `SKILL.md` guide on demand |
| `pantheon.listArtifacts(projectId)` | List uploaded files and worker bundles for a project |
| `pantheon.readArtifact(id)` | Read artifact metadata and text or base64 content |
| `pantheon.saveArtifact(filename, content, contentType, projectId)` | Persist a generated report, CSV, or file as a downloadable artifact |
| `pantheon.webFetch(url, maxChars)` | Fetch a public web page (SSRF-protected, HTML stripped to readable text) |
| `pantheon.webSearch(query, limit)` | Search the web via configured SearXNG or Brave Search provider |

#### 4. `artifacts` and `console.log`

`artifacts.read(id, offset, limit)` slices large files incrementally inside the sandbox, and `artifacts.write(content, mime)` writes raw outputs. `console.log(...)` output is captured in the tool trace preview shown in the collapsible Action Rail.

---

## Automatic `AGENTS.md`, `CLAUDE.md`, and `SKILL.md` Sync

Pantheon keeps harness rules invisible and up to date without manual copy-pasting:

1. Whenever a project repository is attached or cloned by a worker, Pantheon checks for `AGENTS.md`, `CLAUDE.md`, and skill bundles under `.agents/skills/*/SKILL.md` (as well as global skills under `/data/skills/*/SKILL.md`).
2. File contents are SHA-256 hashed and stored in project metadata. When Git commits modify `AGENTS.md` or any skill, the next run automatically detects the hash change and refreshes the stored copy.
3. Instead of injecting every skill's full Markdown into every prompt, Pantheon includes only a compact 1-line index of available skill names and descriptions. When a turn needs a specific procedure, the model calls `pantheon.readSkill("name")` inside Code Mode.
4. Forge agent builds get a short skill guide instead: each skill's name, its front matter description and the path of its `SKILL.md`. The agent reads a skill with `run` (`cat <path>`) only when the brief fits it. A repository skill shadows a global skill of the same name.

The worker image bakes no skills. A Space that wants design or copy guidance adds it under `.agents/skills/` in its own repository.

## Checked Rules in the Build Loop

Enabled checked rules for a Space, plus global rules with an empty `space_id`, run twice. During the build they run as the `checked_rules` sensor, both inside `run_sensors` and in final verification, over the files the attempt changed. A failure is a work mistake, so the same model gets the rule title, file, line and quoted text and repairs it. Delivery then runs the same rules again as the final gate.

Example global rule for prose files:

```json
{"title": "Plain punctuation in prose", "kind": "regex_forbid",
 "spec": {"pattern": "[\\x{2013}\\x{2014}\\x{2026}]", "paths": ["*.md", "**/*.md", "*.html", "**/*.html"],
          "message": "Use a comma, a period or a new sentence instead of a dash or an ellipsis"}}
```

---

## Hybrid Brain Architecture

Pantheon's Brain stores durable engineering memory across two scopes (`global` and `project:<id>`) and four structured layers:

- **`decision`**: architectural choices and tradeoffs that should not be re-litigated.
- **`constraint`**: hard operational rules, security boundaries, and invariants.
- **`world_fact`**: verified facts about infrastructure, services, endpoints, or codebases.
- **`experience`**: lessons learned from debugging incidents or failed builds.

### Three-Stage Hybrid Retrieval Pipeline

When `POST /api/v1/brain/recall` (or automatic prompt assembly) queries the Brain, Pantheon executes a hybrid retrieval pipeline:

1. **Lexical retrieval**: in-process BM25 and trigram similarity catch exact identifiers, error strings, flags, and filenames, with PostgreSQL `tsvector` + GIN boosts when available.
2. **Semantic vector retrieval**: when `brain.embedUrl` and `brain.embedModel` are configured (for example `bge-embedding-m3`), Pantheon embeds the query and ranks claims by vector similarity alongside lexical hits using Reciprocal Rank Fusion (RRF).
3. **Cross-encoder reranking**: when `brain.rerankUrl` and `brain.rerankModel` are configured (for example `bge-reranker-v2-m3`), the top candidate claims are scored jointly against the query to surface the highest-precision memories.

### Retain, Recall, and Reflect APIs

```bash
# Save a durable decision
pantheon api brain retain \
  --scope project:payments-api \
  --layer decision \
  --statement "Use in-memory token bucket fallback whenever REDIS_URL is unset in staging."

# Hybrid search across a project
pantheon api brain recall --query "rate limiter fallback" --project-id payments-api

# Recompile the project's context packet from active claims and recent runs
pantheon api brain reflect --project-id payments-api
```

### Compiled Context Packets and Relation-Aware Brain Explorer

Rather than replaying hundreds of raw past messages, Pantheon maintains a **Compiled Context Packet** per project (regenerated automatically on project updates or via `brain reflect`). The packet distills active constraints, key decisions, repo metadata, and the latest verified resume into a compact, token-counted brief injected at the start of Stream and worker turns.

Inside the PWA **Brain Inspector** drawer, you can filter memories by project and layer, add or prune claims, and expand **Related** claims linked through shared entities and scopes to jump directly between connected decisions.

---

## Authoring `AGENTS.md` and `SKILL.md` for Pantheon

Pantheon follows open repository conventions so the same instructions work across local editors and autonomous cluster workers.

### Repository `AGENTS.md`

Place project-wide constraints, test commands, and architectural invariants in `AGENTS.md` (or `CLAUDE.md`) at the root of any attached repository:

```markdown
# Payments API Engineering Rules

- Run `go test -race ./...` and `go vet ./...` before finishing any change.
- Never log card numbers, bearer tokens, or raw request headers.
- Keep HTTP handlers thin and place business logic in `internal/billing/`.
- Every new database migration must be idempotent and reversible.
```

### Lazy-Loaded `SKILL.md` Bundles

Store specialized operational workflows under `.agents/skills/<name>/SKILL.md` in a repository (or globally on the control plane PVC under `/data/skills/<name>/SKILL.md`):

```markdown
---
name: release-checklist
description: Steps to bump chart versions, verify helm lint, and tag a release.
---

# Release Checklist

1. Bump `version` and `appVersion` in `charts/app/Chart.yaml`.
2. Run `helm lint charts/app` and `helm template app charts/app > /dev/null`.
3. Update `CHANGELOG.md` and tag `vX.Y.Z`.
```

Pantheon indexes only the `name` and `description` header in the system prompt. When a run needs the checklist, the model executes:

```js
const guide = pantheon.readSkill("release-checklist");
return guide;
```

## Practical Code Mode Script Example

A single `execute_code` invocation can combine cluster diagnostics, cross-project Brain lookup, and artifact generation in one round trip:

```js
// 1. Inspect recent errors via allowlisted MCP route
const logs = mcp.call("logs", "query", {
  app: "payments-api",
  level: "error",
  limit: 20,
});

// 2. Check whether another project already documented this failure mode
const prior = pantheon.recallAcrossProjects("REDIS_URL fallback", 3);

// 3. Save a downloadable incident report artifact for the user
const report = JSON.stringify({ count: logs.length, prior, sample: logs.slice(0, 5) }, null, 2);
const art = pantheon.saveArtifact("staging-incident.json", report, "application/json", "payments-api");

return { errorCount: logs.length, priorMatches: prior.length, artifactId: art.id };
```

## External Workspace MCP Server (`/mcp/workspace`)

Internal model turns connect to `/mcp` (alias `/mcp/codemode`), which stays strictly at 2 tools (`discover_apis` and `execute_code`) for maximum token efficiency. External MCP clients can connect directly over StreamableHTTP to `/mcp/workspace` (or over stdio via `pantheon mcp`), which exposes typed high-signal workspace tools alongside `discover_apis` and `execute_code`:

- `pantheon_status`: server version, namespace, database, Space, change and run counts, and quota pools.
- `pantheon_projects`: list projects or inspect one project with attached repos, resume, claims, tasks, and runs.
- `pantheon_recall` and `pantheon_retain`: hybrid Brain search and durable claim retention.
- `pantheon_spark`: capture a Spark or pass `build: true` to start a durable worker run.
- `pantheon_inbox` and `pantheon_steer`: list or inspect the pending decision cards of the legacy card API and steer active worker runs mid-flight.
- `pantheon_ask`: run an ephemeral side question against Pantheon chat without writing to main Stream history.

