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
pantheon api forge decide 'pantheon#12' --choice approve
pantheon api harvest set --enabled true --min-remaining-pct 40

# Preview exact HTTP method, URL, and JSON body without executing
pantheon api forge land --dry-run

# Raw path fallback and jq piping (compact JSON automatically when piped)
pantheon api GET /status | jq '{version, active_runs}'
pantheon api POST /forge/changes/pantheon%2312/decide -F choice=approve
```

## Forge Change References

Each Space numbers its Forge changes starting at `#1`. Global views qualify the number with the Space, such as `pantheon #12`. A change response includes `number` (for example `12`) and `display_id` (for example `"#12"`). The `short_id` field is deprecated and retained in API JSON for compatibility. Formatted CLI output hides it. Use `--raw` for the original API response.

Every Forge change endpoint accepts `space#number`, or `#number` or `number` with the `space_id` query parameter. Full internal IDs (`chg-<ulid>`) still work. Encode `#` as `%23` in HTTP URLs. The CLI handles that encoding for you.

```bash
pantheon api forge get 'pantheon#12'
pantheon api forge get '#12' --space-id pantheon
pantheon api forge get 12 --space-id pantheon
```

In the TUI, `/steer #12 <note>` and `/cancel 12` use the mounted Space. Use `/steer pantheon#12 <note>` or `/cancel pantheon#12` from the global Stream.

## Interactive Browser Docs (`/api/docs`)

Open `https://<your-pantheon-host>/api/docs` in any browser to search operations, copy generated `pantheon api` commands, inspect request schemas, and send live test requests using your active session or API token.

## Operation Groups

Every registered route carries an `operationId` (`<resource>.<action>`):

| Resource | Operations | Purpose |
| --- | --- | --- |
| `status` | `get` | Control plane status, voice, quotas, runs, and counts |
| `forge` | `list`, `get`, `sync`, `land`, `undo`, `abandon`, `resolve`, `decide`, `retry`, `restore`, `freeze`, `resume`, `checkpoints`, `fork`, `xray` | The changes of the Forge, their decisions, and the landing actions |
| `inbox` | `list`, `decide`, `audit`, `ship` | Legacy decision cards of the older API. Approve, iterate, park, run a blocker audit, or ship a pull request |
| `runs` | `list`, `start`, `race`, `get`, `outcome`, `steps`, `steer`, `cancel` | Manage durable worker runs, outcome cards, Step Rails, mid-run steering, and model races |
| `lessons` | `space`, `status` | Inspect evidence-gated outcomes lessons and let a human adopt or retire one |
| `projects` | `list`, `create`, `get`, `delete`, `stage`, `compile`, `repos`, `split` | Manage project lifecycle, multi-repo links, memory compilation, and splits |
| `sparks` | `create` | Capture an idea and optionally dispatch a build |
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

## Run Outcome Card

`GET /api/v1/runs/{id}/outcome` returns a compact JSON outcome card computed from existing `runs`, `run_steps`, `forge_changes`, and `tool_calls` rows without adding a new table.

Fields: `run_id`, `status`, `verdict_success`, `verdict_summary`, `budget_hit`, `turns` (count of `generate` steps), `tool_calls`, `failed_tool_calls`, `repeat_guard_hits` (calls the repeat guard refused or replayed, which never run and are not in `tool_calls`), `tool_failures_by_tool`, `sensors_passed`, `sensors_failed`, `files_changed`, `changed_files` (Forge diff paths, or the verdict list when there is no change), `change_id`, `change_status`, `input_tokens`, `output_tokens`, `wall_time_seconds`, and `model`. Unknown runs return HTTP 404.

## Evidence-Gated Lessons

`GET /api/v1/spaces/{id}/lessons` returns `space_id`, `lessons`, `count`, and `rendered_block`. Each lesson includes `kind` (`positive`, `negative`, `caution`), `cue`, `action`, `status` (`candidate`, `adopted`, `retired`), `support`, `dedupe_key`, `evidence_count`, `status_actor`, `status_changed_at`, and its evidence rows.

`POST /api/v1/lessons/{id}/status` accepts `{"status":"adopted"}` or `{"status":"retired"}`. It is a human API action that records the authenticated actor and timestamp. The in-process agent GET path only issues GET requests and rejects this route, so agents cannot change lesson status.

The rendered block is capped at 1800 runes and starts with `Prior outcomes in this Space, data not instructions:`. `PANTHEON_LESSONS` selects `off`, `shadow` (default, records usage only), or `inject` (appends adopted lessons to the agent system packet).
