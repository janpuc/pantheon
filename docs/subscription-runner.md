# Subscription Runner

The optional `pantheon-sub-runner` deployment lets Pantheon drive official flat-rate subscription CLIs alongside API-keyed gateway models, keeping all subscription credentials inside a dedicated non-root persistent volume.

## Supported CLIs

| Engine | CLI | Auth Storage on PVC | Usage Probe |
| --- | --- | --- | --- |
| `acp` | `agy` (optional user mount at `/home/pantheon/.local/bin/agy`) | `/auth/home/.antigravity` | `agy -p /quota --output-format json` |
| `pi-rpc` | `@earendil-works/pi-coding-agent` (`pi`) | `/auth/pi` | Shared Google Ultra pool telemetry |
| `claude-cli` | `@anthropic-ai/claude-code` (`claude`) | `/auth/claude` | `claude` usage inspection |
| `codex-cli` | `@openai/codex` (`codex`) | `/auth/home/.codex` | `codex app-server` `account/rateLimits/read` |

## Enabling in Helm

`subscriptionRunner.enabled` defaults to `false` in the public chart. Enable it with a persistent volume and explicit model list:

```yaml
subscriptionRunner:
  enabled: true
  models:
    - sub/agy/gemini-4-neon
    - sub/claude/claude-opus-5-5
    - sub/codex/gpt-6.3-astra
  tokenSecretRef:
    name: pantheon-auth
    key: token
  persistence:
    enabled: true
    size: 1Gi
```

All HTTP calls between `pantheond` and `pantheon-sub-runner` require Bearer token authentication (`Authorization: Bearer <token>`).

## Interactive One-Time Login

Exec into the runner pod and run the built-in helper script:

```bash
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login
```

Check authentication status at any time:

```bash
pantheon api auth subscriptions
```

## Fault-Isolated Quota Probes

Each subscription and flat-rate provider has an isolated probe returning a normalized `PlanQuota` object (multi-window `5h`, `7d`, and model-scoped pools). If any upstream CLI changes its output format, only that probe flips to `parse_error` while retaining the last known good reading marked `stale`. Foreground chat and failover routing keep working without interruption.
