# Pantheon HTTP API

Pantheon exposes a JSON HTTP API under `/api/v1/` (plus `/healthz` and `/readyz`). Every authenticated route accepts a Bearer token (`Authorization: Bearer <token>`) or an OIDC session cookie.

## Calling the API with `pantheon api`

The `pantheon api` command works like `gh api`. It reuses your active profile from `~/.config/pantheon/config.toml` (override with `--profile <name>`), automatically prefixes `/api/v1/` when a path does not start with `/api/`, `/healthz`, or `/readyz`, selects `POST` automatically whenever `-f`, `-F`, or `--input` is provided, pretty-prints JSON on a TTY, and emits compact JSON when piped to `jq`.

```bash
# Discover every live endpoint registered on your server
pantheon api --list

# Read server status, quotas, or open Inbox cards
pantheon api status
pantheon api inbox | jq '.cards[].title'

# Trigger mutations with string (-f) or typed JSON (-F) fields
pantheon api runs -f project_id=demo -f brief="Add health endpoint"
pantheon api PUT superpowers/harvest -F enabled=true -F min_remaining_pct=40
pantheon api brain/recall -f query="worker tool cache" -F limit=5
pantheon api DELETE projects/demo

# Pipe a raw JSON payload from stdin
echo '{"project_id":"demo","brief":"Build CLI parser"}' | pantheon api runs/race --input -
```

## Endpoint Reference

Run `pantheon api --list` against your running server for the live catalog from `GET /api/v1/endpoints`.

### Discovery, Health, and Auth

| Method | Path | Summary |
| --- | --- | --- |
| `GET` | `/healthz` | Server health and version check |
| `GET` | `/readyz` | Server readiness check |
| `GET` | `/api/v1/endpoints` | List all registered Pantheon HTTP API endpoints |
| `GET` | `/api/v1/status` | Control plane status, voice, quotas, runs, and counts |
| `GET` | `/api/v1/auth/me` | Current authentication state and mode |
| `POST` | `/api/v1/auth/logout` | Clear current browser session |
| `GET` | `/api/v1/auth/subscriptions` | Subscription CLI runner reachability and login status |

### Projects and Sparks

| Method | Path | Summary |
| --- | --- | --- |
| `GET` | `/api/v1/projects` | List all projects |
| `POST` | `/api/v1/projects` | Create or update a project |
| `GET` | `/api/v1/projects/{id}` | Get project details, runs, tasks, and context |
| `DELETE` | `/api/v1/projects/{id}` | Delete a project and its tasks, runs, and claims |
| `POST` | `/api/v1/projects/{id}/stage` | Transition project lifecycle stage or wake condition |
| `POST` | `/api/v1/projects/{id}/compile` | Compile project memory context |
| `PUT` | `/api/v1/projects/{id}/repos` | Update linked Git repositories for a project |
| `POST` | `/api/v1/projects/{id}/split` | Split a project into two projects transactionally |
| `POST` | `/api/v1/sparks` | Capture a spark and optionally start a build |

### Inbox and Shipping

| Method | Path | Summary |
| --- | --- | --- |
| `GET` | `/api/v1/inbox` | List open Inbox decision cards |
| `POST` | `/api/v1/inbox/{id}/decide` | Resolve an Inbox card (`approve`, `iterate`, or `park`) |
| `POST` | `/api/v1/inbox/{id}/audit` | Run opt-in cross-family blocker audit on a card |
| `POST` | `/api/v1/inbox/{id}/ship` | Scan for secrets and open a GitHub pull request |

### Stream and Compare

| Method | Path | Summary |
| --- | --- | --- |
| `GET` | `/api/v1/stream/events` | List recent Stream events |
| `POST` | `/api/v1/stream/chat` | Send a Stream prompt or quick question (supports SSE) |
| `POST` | `/api/v1/stream/undo` | Undo the last Stream turn |
| `POST` | `/api/v1/stream/compare` | Compare two models side by side |
| `POST` | `/api/v1/compare/vote` | Record a winner vote for an A/B model comparison |
| `GET` | `/api/v1/agui/stream` | Subscribe to live server-sent events |

### Worker Runs and Step Rail

| Method | Path | Summary |
| --- | --- | --- |
| `GET` | `/api/v1/runs` | List worker runs |
| `POST` | `/api/v1/runs` | Start a durable worker run |
| `POST` | `/api/v1/runs/race` | Race two models in parallel worker runs |
| `GET` | `/api/v1/runs/{id}` | Get worker run status and verdict |
| `GET` | `/api/v1/runs/{id}/steps` | Get live Step Rail and steering notes for a run |
| `POST` | `/api/v1/runs/{id}/steer` | Inject a mid-run steering note into an active run |
| `POST` | `/api/v1/runs/{id}/cancel` | Cancel an active worker run |

### Models, Quotas, Policy, and Scoreboard

| Method | Path | Summary |
| --- | --- | --- |
| `GET` | `/api/v1/tanks` | List configured models, quota pools, and spend |
| `POST` | `/api/v1/tanks/select` | Select foreground chat model |
| `POST` | `/api/v1/tanks/refresh` | Trigger on-demand refresh of all quota probes |
| `GET` | `/api/v1/policy` | Get 5-role model routing policy |
| `PUT` | `/api/v1/policy` | Save a global or per-project model role override |
| `DELETE` | `/api/v1/policy` | Delete a model role override |
| `GET` | `/api/v1/scoreboard` | Get personal model scoreboard and savings |
| `GET` | `/api/v1/evaluations` | List recorded model evaluations |
| `POST` | `/api/v1/evaluations` | Record a model evaluation |

### Memory (Brain), Artifacts, Push, and Automation

| Method | Path | Summary |
| --- | --- | --- |
| `GET` | `/api/v1/brain/claims` | List stored memory claims |
| `POST` | `/api/v1/brain/retain` | Store a new durable memory claim |
| `POST` | `/api/v1/brain/recall` | Hybrid lexical and semantic memory recall |
| `POST` | `/api/v1/brain/claims/{id}/status` | Update or supersede a memory claim |
| `POST` | `/api/v1/brain/reflect` | Refresh project memory context |
| `POST` | `/api/v1/brain/compact` | Compact older stream history into memory claims |
| `GET` | `/api/v1/artifacts` | List stored artifacts |
| `POST` | `/api/v1/artifacts` | Upload a local file as an artifact |
| `GET` | `/api/v1/artifacts/{id}` | Inspect artifact metadata or verified bundle |
| `GET` | `/api/v1/artifacts/{id}/download` | Download raw artifact file content |
| `GET` | `/api/v1/push/vapid-public-key` | Get Web Push public key and subscription count |
| `POST` | `/api/v1/push/subscribe` | Register a browser Web Push subscription |
| `DELETE` | `/api/v1/push/subscribe` | Remove a browser Web Push subscription |
| `POST` | `/api/v1/push/test` | Send a test push notification to registered devices |
| `POST` | `/api/v1/momentum/decay-check` | Evaluate project inactivity decay rules |
| `POST` | `/api/v1/superpowers/wake-check` | Evaluate wake conditions on parked projects |
| `GET` | `/api/v1/superpowers/harvest` | Get opt-in spare-quota harvest policy |
| `PUT` | `/api/v1/superpowers/harvest` | Update opt-in spare-quota harvest policy |
| `POST` | `/api/v1/superpowers/harvest/run` | Run spare-quota maintenance tasks |

### Sandbox and Agent Protocols

| Method | Path | Summary |
| --- | --- | --- |
| `POST` | `/api/v1/codemode/discover` | Discover available sandbox APIs and tools |
| `POST` | `/api/v1/codemode/execute` | Execute a sandboxed script directly |
| `POST` | `/api/v1/acp` | JSON-RPC Agent Client Protocol over HTTP |
| `GET` | `/api/v1/acp/ws` | JSON-RPC Agent Client Protocol over WebSocket |
