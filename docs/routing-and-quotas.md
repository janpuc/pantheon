# Routing and Quotas

Pantheon treats models as interchangeable engines governed by explicit work roles and an explicit tier of each model. You decide which model speaks to you in chat, which models execute background builds, when failover happens, and how flat-rate subscription pools are balanced against pay-per-token API gateways.

## The Four Model Tiers

Every configured model carries a tier. The tier says how expensive and how strong the model is, and it decides where the model may be used.

| Tier | Meaning | Typical use |
| --- | --- | --- |
| `frontier` | The strongest models. They are never picked silently | Explicit `/deep` answers, an explicit model choice, and a decision you approve in the Forge |
| `workhorse` | The daily drivers of chat, code and review | The default for interactive work and for background builds |
| `fast` | Cheap and quick models for bulk work | Build briefs, parallel sub-queries, titles, and memory compaction |
| `micro` | Tiny local or remote models for micro tasks | Inline ghost text, short slugs, command classification |

Set the tier per model in the server config:

```yaml
models:
  - id: sub/claude/<model>
    tier: workhorse
  - id: sub/codex/<model>
    tier: workhorse
  - id: sub/agy/<model>
    tier: fast
  - id: local/<model>
    tier: micro
```

A model without a tier inherits one from its cost tier. A `local` model becomes `micro` automatically. The tier of a model is shown in the Picker, in the Quotas cockpit and in the Routing tab.

## The Five Work Roles

Every LLM call inside Pantheon belongs to one explicit role configured in `values.yaml` under `roles:` and editable at runtime globally or per Space through `POST /api/v1/policy`.

| Role | Purpose | Automatic Effort | Quota Failover Behavior |
| --- | --- | --- | --- |
| `chat` | Interactive foreground voice in Stream | `high` | **Strictly pinned.** Never silently swapped when quota runs low. Warns when the pool of the pinned model runs low. |
| `code` | Durable background worker builds and iterations | `high` | **Quota-aware failover.** Automatically switches to the next fallback when a pool crosses `90%` used (`<= 10%` remaining) to preserve `chat` headroom. |
| `fast` | Build briefs, parallel sub-queries, titles, Brain distillation | `low` | Prioritizes fast cloud or flat-rate models. Falls back cleanly down the chain. |
| `deep` | Explicit `/deep` prompts and Frontier escalations | `max` | Fails over across the configured frontier fallbacks when rate-limited. |
| `review` | Optional independent cross-family review of a change (blockers only) | `high` | **Opt-in** (`enabled: false` by default). Picks a different model family than the builder when configured. |

A sixth helper role, `microTask`, is not a work role. It serves inline ghost text, short slugs and command classification. It is scoped to a tiny local or remote model and returns empty when it is unconfigured or slow.

### Declarative Role Configuration Example

```yaml
roles:
  chat:
    primary: sub/claude/<model>
    fallbacks: []
  code:
    primary: sub/codex/<model>
    fallbacks:
      - sub/claude/<model>
      - anthropic/<model>
  fast:
    primary: sub/agy/<model>
    fallbacks:
      - anthropic/<model>
  deep:
    primary: sub/claude/<model>
    fallbacks:
      - sub/codex/<model>
  review:
    enabled: false
    primary: sub/codex/<model>
    fallbacks: []
  microTask: local/<model>
```

### Why `chat` Is Strictly Pinned

Silent mid-conversation model swaps destroy trust: tone, formatting, and reasoning depth suddenly change without warning. Pantheon therefore locks `chat` to your chosen primary model. Meanwhile, `code` runs in the background and automatically fails over once a flat-rate pool reaches `90%` utilization so background builds never drain the pool you rely on for interactive chat.

### Frontier Escalation (`escalateToFrontier`)

`roles.escalateToFrontier` decides when a build may reach the `frontier` tier. It has three values and the default is `gate`.

| Value | Behaviour |
| --- | --- |
| `gate` | A build never reaches the Frontier tier on its own. When the workhorse models are exhausted, the change in the Forge turns into a change that needs you and asks whether to approve the Frontier run. |
| `never` | A build never reaches the Frontier tier. The build stops with the workhorse models it has. |
| `auto` | A build may use the `deep` policy automatically from the second attempt after a failure. |

```yaml
roles:
  escalateToFrontier: gate
```

The `deep` role description in the Quotas cockpit follows this setting, so the policy you read is the policy that runs.

---

## Cost Tiers of a Model

The `cost_tier` of a model says how it is billed and which quota pool it draws on. It is inferred from the model prefix and can be set explicitly with `costTier`.

| `cost_tier` | Meaning |
| --- | --- |
| `included` | A flat-rate subscription CLI served through the subscription runner (`sub/<provider>/<model>`). Actual spend is zero, and Pantheon computes the estimated included value with reference token pricing. |
| `flat` | A flat-rate API plan with a monthly window, for example a token plan. The money is already paid, the window is the month. |
| `metered` | A pay-per-token API gateway (`anthropic/...`, `openai/...`, `google/...`). Actual dollar cost is recorded per request and per durable run. |
| `local` | A self-hosted local inference endpoint (`local/...`). Zero external cost and zero rate limits. |

The tier order used when the router picks a tank is `local` first, then `included`, then `flat`, then `metered`.

---

## Flat-Rate Subscription Pools vs Pay-Per-Token Gateways

A quota pool is a billing account with one or more quota windows. Every window resets on its own, so a pool can be healthy on the week while the 5 hour window is nearly empty.

- **Independent windows**: a pool reports one reading per window, for example `5h`, `week` and `month`. Each window carries its own remaining share, its own reset time and its own model scope.
- **The binding window**: the pool reads as the window with the least remaining share. That is the number the router and the status line use.
- **Model scope**: a window can apply to every model of the pool or to a family of models only.
- **Rate limits**: a pool can be rate limited until a point in time. While it is, every model on it reads as empty.

When `code` resolves a model, Pantheon inspects live pool headroom before dispatching a worker:

1. Check the primary model's pool in the quota cache (`internal/usage/`).
2. If the pool is rate limited or its tightest active window has `<= 10%` remaining (`>= 90%` used), skip to the next healthy fallback in order.
3. Prefer other `included` and `flat` pools before spilling over to `metered` API gateways.
4. Record the exact `route_reason` (for example `pinned`, `quota_failover(92% used)`, or `project_override`) on the run, on the change and on the Stream turn metadata so routing decisions are always transparent.

### The Low Pool Warning

When the pool of your foreground model drops below `15%` left in its binding window, the status payload carries a `low_pool_warning`:

```json
{
  "pool": "claude",
  "pool_label": "Claude",
  "window": "5h",
  "left_pct": 9,
  "reset_at": "2026-01-01T13:30:00Z",
  "next_model": { "model": "sub/codex/<model>", "display_name": "Codex" }
}
```

The terminal workspace shows the warning on the rail and the PWA shows it on the Quotas drawer. The chat model is never swapped for you, so the warning names the fallback that would take over.

---

## Overrides Versus GitOps Config

Global defaults live in the server config (`/etc/pantheon/config.yaml`). A runtime override is stored in the database and takes precedence over that file. `GET /api/v1/policy` shows both sides, so you can always see whether the live routing differs from the file in your repository.

| Field | Meaning |
| --- | --- |
| `primary_model` | The model that runs right now |
| `fallbacks` | The fallback chain that runs right now |
| `config_primary` | The primary model that the config file declares |
| `config_fallbacks` | The fallback chain that the config file declares |
| `is_override` | `true` when the live values differ from the config file |
| `effective_scope` | `global` or `project:<id>`, the scope that won |
| `override_scope` | The scope the override was set on |
| `override_updated_at` | When the override was written |
| `description` | A plain sentence that explains the role |

Any Space can override one or more roles without touching the global settings. For example, a Rust systems repository might pin `code` to a different model while keeping the global `code` unchanged:

```bash
pantheon api models policy-set \
  --scope project:storage-engine \
  --role code \
  --primary-model sub/codex/<model>
```

Inspect effective policies for the global scope or for a specific Space:

```bash
pantheon api models policy
pantheon api models policy --project-id storage-engine
```

Clear an override with the delete operation. The live values then fall back to the config file again:

```bash
pantheon api models policy-delete --scope project:storage-engine --role code
```

---

## Personal Scoreboard and Telemetry

Every Stream turn and durable run records structured performance metrics into PostgreSQL or SQLite so you can compare models on your own real workload instead of synthetic benchmarks:

- **TTFT (Time to First Token)**: measured from request dispatch to the first token in milliseconds.
- **Throughput (`tok/s`)**: output tokens divided by streaming generation duration.
- **Token accounting**: `input_tokens`, `cached_tokens`, `output_tokens`, `cost_usd` (actual metered spend), and `saved_usd` (equivalent API value saved on `included` and `flat` tiers).
- **Build pass rate**: percentage of worker runs per model that passed all deterministic sensors on the first pass vs after the Loop-Breaker escalation.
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

Force an immediate probe refresh, for example right after a 5 hour window resets:

```bash
pantheon api models refresh
```

When `serviceMonitor.enabled=true`, Pantheon also exports live pool gauges to Prometheus:

- `pantheon_tank_remaining_pct{pool,window,model_scope}`
- `pantheon_tank_reset_timestamp_seconds{pool,window,model_scope}`
- `pantheon_quota_probe_ok{pool}`

---

## Inspecting Live Routing and Cost Accounting

Every response from `GET /api/v1/status` includes the active tanks list, the live quota windows, the effective policies and the aggregated usage ledger. Inspect them directly with `pantheon api`:

```bash
# View configured model tanks with their cost tier and model tier, and the quota pools
pantheon api models quotas

# View live quota snapshots across all configured pools
pantheon api models quotas

# Trigger an immediate refresh across all probes
pantheon api models refresh

# Compare two models side by side without modifying Stream history
pantheon api models compare \
  --model-a sub/claude/<model> \
  --model-b sub/codex/<model> \
  --prompt "Summarize tradeoffs between token-bucket and leaky-bucket rate limiters in Go."
```

## Example Policy Override JSON (`POST /api/v1/policy`)

Runtime overrides persist in PostgreSQL or SQLite and take precedence over the config file. Delete an override to fall back to your GitOps config:

```json
{
  "scope": "project:payments-api",
  "policies": [
    {
      "role": "code",
      "primary": "sub/codex/<model>",
      "fallbacks": [
        "sub/claude/<model>",
        "anthropic/<model>"
      ],
      "enabled": true
    },
    {
      "role": "review",
      "primary": "sub/claude/<model>",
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
