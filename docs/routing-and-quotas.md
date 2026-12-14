# Routing and Quotas

Pantheon treats models as interchangeable engines governed by explicit work roles rather than one global dropdown. You decide which model speaks to you in chat, which models execute background builds, when failover happens, and how flat-rate subscription pools are balanced against pay-per-token API gateways.

## The Five Work Roles (Plus Micro-Tasks)

Every LLM call inside Pantheon belongs to one explicit role configured in `values.yaml` under `roles:` and editable at runtime globally or per project through the PWA Policy drawer or `POST /api/v1/policy`.

| Role | Purpose | Automatic Effort | Quota Failover Behavior |
| --- | --- | --- | --- |
| `chat` | Interactive foreground voice in Stream | `high` | **Strictly pinned.** Never silently swapped when quota runs low. Warns when remaining quota approaches `0%`. |
| `code` | Durable background worker builds and iterations | `high` | **Quota-aware failover.** Automatically switches to the next fallback when a pool crosses `90%` used (`<= 10%` remaining) to preserve `chat` headroom. |
| `fast` | Sparks, parallel `llm.map` fan-outs, titles, Brain distillation | `low` | Prioritizes fast cloud or flat-rate flash models. Falls back cleanly down the chain. |
| `deep` | Explicit `/deep` prompts and Loop-Breaker strike-2 escalations | `max` | Fails over across configured frontier fallbacks when rate-limited. |
| `review` | Independent cross-family Inbox card Audit (blockers only) | `high` | **Opt-in** (`enabled: false` by default). Picks a different model family than the builder when configured. |
| `microTask` | Inline ghost-text autocomplete (`/api/v1/stream/suggest`) and short slugs | `none` | Strictly scoped to a fast local or tiny model. Returns empty silently if unconfigured or slow. |

### Declarative Role Configuration Example

```yaml
roles:
  chat:
    primary: sub/claude/claude-sonnet
    fallbacks: []
  code:
    primary: sub/claude/claude-sonnet
    fallbacks:
      - sub/codex/gpt-5-codex
      - anthropic/claude-sonnet
      - openai/gpt-4.1
  fast:
    primary: openai/gpt-4.1-mini
    fallbacks:
      - anthropic/claude-haiku
  deep:
    primary: sub/claude/claude-opus
    fallbacks:
      - sub/codex/gpt-5-codex
      - anthropic/claude-opus
  review:
    enabled: false
    primary: sub/codex/gpt-5-codex
    fallbacks:
      - openai/gpt-4.1
  microTask: local/qwen3-1.7b
```

### Why `chat` Is Strictly Pinned

Silent mid-conversation model swaps destroy trust: tone, formatting, and reasoning depth suddenly change without warning. Pantheon therefore locks `chat` to your chosen primary model. Meanwhile, `code` runs in the background and automatically fails over once a flat-rate pool reaches `90%` utilization so background builds never drain the pool you rely on for interactive chat.

### Narrow Scope for Local `microTask` Models

Small local models (such as a `1.7B` model running on CPU or a modest GPU) are fast enough for inline ghost-text completions and short titles, but weak at multi-step planning or code synthesis. Keeping `microTask` isolated from `fast` ensures Sparks, `llm.map`, and Brain distillation stay sharp while typing autocomplete burns zero cloud quota.

---

## Flat-Rate Subscription Pools vs Pay-Per-Token Gateways

Pantheon models belong to one of three cost tiers tracked in the router and usage ledger:

- **`included`**: flat-rate subscription CLIs served via `pantheon-sub-runner` (`sub/<provider>/<model>`) or flat-rate coding plans. Actual spend is `$0.00`, and Pantheon computes estimated **Included Saved** value using reference token pricing.
- **`metered`**: pay-per-token OpenAI-compatible API gateways (`anthropic/...`, `openai/...`, `google/...`). Actual dollar cost is recorded per request and per durable run.
- **`local`**: self-hosted local inference endpoints (`local/...`). Zero external cost and zero rate limits.

When `code` resolves a model, Pantheon inspects live pool headroom before dispatching a worker:

1. Check the primary model's pool in the quota cache (`internal/usage/`).
2. If the pool is rate-limited (`limited_until > now`) or its tightest active window (`5h`, `7d`, or model-scoped pool) has `<= 10%` remaining (`>= 90%` used), skip to the next healthy fallback in order.
3. Prefer other `included` subscription pools before spilling over to `metered` API gateways.
4. Record the exact `route_reason` (for example `pinned`, `quota_failover(92% used)`, or `project_override`) on the run, Inbox card, and Stream turn metadata so routing decisions are always transparent.

---

## Per-Project Overrides

Global defaults live in `/etc/pantheon/config.yaml` (and optional global database overrides). Any project can override one or more roles without touching global settings. For example, a Rust systems repository might pin `code` to a specific frontier model while keeping global `code` unchanged:

```bash
pantheon api models policy-set \
  --scope project:storage-engine \
  --role code \
  --primary sub/codex/gpt-5-codex
```

Inspect effective policies for global scope or a specific project:

```bash
pantheon api models policy
pantheon api models policy --project-id storage-engine
```

---

## Personal Scoreboard and Telemetry

Every Stream turn and durable RunWorkflow records structured performance metrics into PostgreSQL or SQLite so you can compare models on your own real workload instead of synthetic benchmarks:

- **TTFT (Time to First Token)**: measured from request dispatch to first SSE delta in milliseconds.
- **Throughput (`tok/s`)**: output tokens divided by streaming generation duration.
- **Token accounting**: `input_tokens`, `cached_tokens`, `output_tokens`, `cost_usd` (actual metered spend), and `saved_usd` (equivalent API value saved on `included` tiers).
- **Build pass rate**: percentage of worker runs per model that passed all deterministic sensors on the first pass vs after Loop-Breaker escalation.
- **Side-by-side votes**: wins and ties recorded from the **Compare** drawer (`POST /api/v1/models/compare`) and **Best-of-2 Races** (`POST /api/v1/runs/race`).

Query the live scoreboard from the CLI:

```bash
pantheon api models scoreboard
```

---

## Live Quota Probes and On-Demand Refresh

Background quota probes run every `quotaProbes.refreshMinutes` (default `5` minutes) inside isolated per-provider parsers. A format change or transient timeout in one provider marks only that pool `stale` or `parse_error`, preserving its last known windows and never blocking chat or worker execution.

Inspect live quota windows across all configured pools:

```bash
pantheon api models quotas
```

Force an immediate probe refresh (for example right after a 5-hour window resets):

```bash
pantheon api models refresh
```

When `serviceMonitor.enabled=true`, Pantheon also exports live pool gauges to Prometheus:

- `pantheon_tank_remaining_pct{pool,window,model_scope}`
- `pantheon_tank_reset_timestamp_seconds{pool,window,model_scope}`
- `pantheon_quota_probe_ok{pool}`

---

## Inspecting Live Routing and Cost Accounting

Every response from `GET /api/v1/status` includes the active tanks list, live quota windows, and aggregated usage ledger. Inspect them directly with `pantheon api`:

```bash
# View configured model tanks and their cost tiers
pantheon api models list

# View live quota snapshots across all configured pools
pantheon api models quotas

# Trigger an immediate refresh across all probes
pantheon api models refresh

# Compare two models side by side without modifying Stream history
pantheon api models compare \
  --model-a sub/claude/claude-sonnet \
  --model-b sub/codex/gpt-5-codex \
  --prompt "Summarize tradeoffs between token-bucket and leaky-bucket rate limiters in Go."
```

## Example Policy Override JSON (`POST /api/v1/policy`)

Runtime overrides persist in PostgreSQL or SQLite and take precedence over `/etc/pantheon/config.yaml`. Clear an override by sending an empty primary to fall back to your GitOps Helm config:

```json
{
  "scope": "project:payments-api",
  "policies": [
    {
      "role": "code",
      "primary": "sub/codex/gpt-5-codex",
      "fallbacks": [
        "sub/claude/claude-sonnet",
        "openai/gpt-4.1"
      ],
      "enabled": true
    },
    {
      "role": "review",
      "primary": "sub/claude/claude-opus",
      "fallbacks": [],
      "enabled": true
    }
  ]
}
```

## Recommended Prometheus Alerts for Quotas

If you monitor your cluster with Alertmanager, pair `pantheon_quota_probe_ok` and `pantheon_tank_remaining_pct` with quiet alerts:

```yaml
groups:
  - name: pantheon-quotas
    rules:
      - alert: PantheonQuotaProbeFailing
        expr: pantheon_quota_probe_ok == 0
        for: 30m
        labels:
          severity: warning
        annotations:
          summary: "Pantheon quota probe failing for pool {{ $labels.pool }}"

      - alert: PantheonChatPoolLow
        expr: pantheon_tank_remaining_pct{window="5h"} < 10
        for: 5m
        labels:
          severity: info
        annotations:
          summary: "Pantheon pool {{ $labels.pool }} has less than 10% remaining"
```
