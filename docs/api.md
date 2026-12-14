# Pantheon HTTP API and OpenAPI 3.1 Reference

Pantheon exposes a live OpenAPI 3.1.0 specification at `GET /api/v1/openapi.json` (protected by normal server authentication) and a zero-CDN interactive API reference at `GET /api/docs`.

## Operation-Driven CLI (`pantheon api`)

`pantheon api` fetches and caches `/api/v1/openapi.json` under your XDG cache directory (10-minute TTL, pass `--refresh` to force a refresh) so every server operation is available as `<resource> <action>` with positional path parameters and typed `--flags`:

```bash
# List all grouped operations live from OpenAPI 3.1
pantheon api

# List actions under one resource
pantheon api runs

# Inspect method, path, params, typed flags, and an example
pantheon api runs steer --help

# Invoke operations with positional path args and typed flags
pantheon api status
pantheon api runs steer <id> --message "Keep it minimal"
pantheon api inbox ship <id> --draft
pantheon api harvest set --enabled true --min-remaining-pct 40

# Preview exact HTTP method, URL, and JSON body without executing
pantheon api inbox ship --draft --dry-run

# Raw path fallback and jq piping (compact JSON automatically when piped)
pantheon api GET /status | jq '{version, active_runs}'
pantheon api POST /inbox/<id>/ship -F draft=true
```

## Interactive Browser Docs (`/api/docs`)

Open `https://<your-pantheon-host>/api/docs` in any browser to search operations, copy generated `pantheon api` commands, inspect request schemas, and send live test requests using your active session or API token.

## Operation Groups

Every registered route carries an `operationId` (`<resource>.<action>`):

| Resource | Operations | Purpose |
| --- | --- | --- |
| `status` | `get` | Control plane status, voice, quotas, runs, and counts |
| `inbox` | `list`, `decide`, `audit`, `ship` | Review cards, approve or iterate, run blocker audits, and ship PRs |
| `runs` | `list`, `start`, `race`, `get`, `steps`, `steer`, `cancel` | Manage durable worker runs, Step Rails, mid-run steering, and model races |
| `projects` | `list`, `create`, `get`, `delete`, `stage`, `compile`, `repos`, `split` | Manage project lifecycle, multi-repo links, memory compilation, and splits |
| `sparks` | `create` | Capture a spark and optionally dispatch a build |
| `models` | `policy`, `policy-set`, `policy-delete`, `scoreboard`, `quotas`, `select`, `refresh`, `compare`, `vote`, `evaluations`, `evaluate` | Configure 5-role routing, inspect quotas and scoreboard, and compare models |
| `brain` | `claims`, `retain`, `recall`, `claim-status`, `reflect`, `compact` | Hybrid memory recall, claim curation, reflection, and compaction |
| `stream` | `events`, `chat`, `undo`, `suggest`, `agui` | Foreground stream turns, undo, ghost-text suggest, and live SSE events |
| `artifacts` | `list`, `upload`, `get`, `download` | Upload, inspect, and download files and verified bundles |
| `wake` | `check`, `decay` | Evaluate Watch & Wake conditions and inactivity decay |
| `harvest` | `get`, `set`, `run` | Inspect, configure, and run opt-in spare-quota maintenance |
| `push` | `key`, `subscribe`, `unsubscribe`, `test` | Native Web Push key, subscriptions, and test alerts |
| `auth` | `me`, `logout`, `subscriptions` | Authentication status and subscription CLI runner health |
| `sandbox` | `discover`, `execute` | Inspect and invoke isolated sandbox scripts |
| `system` | `health`, `ready`, `endpoints`, `openapi` | Health, readiness, flat endpoint catalog, and OpenAPI 3.1 spec |
| `acp` | `call`, `ws` | Agent Client Protocol over HTTP and WebSocket |
