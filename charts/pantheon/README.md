# Pantheon Helm Chart

Deploys [Pantheon](https://pantheon.is), a Kubernetes-native AI operating system combining Universal Code Mode, recursive language model (RLM) execution, durable Restate workflows, a persistent Space Brain, an interactive TUI, and an iOS-ready PWA.

- Homepage: [https://pantheon.is](https://pantheon.is)
- Source: [https://github.com/janpuc/pantheon](https://github.com/janpuc/pantheon)
- API Reference: [docs/api.md](https://github.com/janpuc/pantheon/blob/main/docs/api.md)

## Quick Install

Install the OCI Helm chart directly from GitHub Container Registry:

```bash
helm upgrade --install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 1.36.2 \
  --namespace ai \
  --create-namespace \
  --set gateway.llmUrl=http://litellm.ai.svc.cluster.local:4000/v1 \
  --set gateway.defaultModel=openai/<model>
```

For GitOps deployments with Flux v2, pair an `OCIRepository` pointing at `oci://ghcr.io/janpuc/charts/pantheon` with a `HelmRelease` carrying your declarative values.

## Values Overview

| Key | Default | Description |
| --- | --- | --- |
| `image.repository` | `ghcr.io/janpuc/pantheon` | Control plane container image |
| `database.driver` | `sqlite` | Storage backend (`sqlite` or `postgres` via `database.dsnSecretRef`) |
| `persistence.enabled` | `true` | Persistent volume for SQLite state, artifacts, and workspaces |
| `restate.enabled` | `true` | Embedded Restate server for durable journaled workflows |
| `worker.driver` | `k8s-job` | Isolated worker runtime (`k8s-job` or `local`) |
| `sandboxWarmPool.enabled` | `false` | Optional reusable worker sandboxes. Observed claims take roughly 0.3 to 0.9 seconds, far faster than a cold Job |
| `worker.toolCache.enabled` | `false` | Optional shared `mise` tool-cache PVC co-located with the server |
| `subscriptionRunner.enabled` | `false` | Optional sidecar for subscription CLIs (`pi`, `claude`, `codex`, `agy`) |
| `gateway.llmUrl` | `""` | OpenAI-compatible LLM gateway base URL |
| `gateway.mcpBaseUrl` | `""` | Optional MCP gateway base URL for `gateway.mcpRoutes` |
| `gateway.models` | `[]` | Legacy logical models exposed in the router |
| `models[].displayName` | Last segment of the model ID | Short model label in status and the picker |
| `models[].contextWindow` | `128000` | Input context window in tokens for the status meter |
| `roles` | `{}` | Declarative 5-role model routing (`chat`, `code`, `fast`, `deep`, `review`, `microTask`) |
| `brain.embedUrl` | `""` | Optional embeddings endpoint for hybrid semantic recall |
| `brain.rerankUrl` | `""` | Optional reranker endpoint for Brain recall |
| `auth.mode` | `token` | Authentication mode (`none`, `token`, or `oidc`) |
| `ssh.enabled` | `false` | Optional embedded Wish SSH server serving the interactive TUI (fail-closed public-key auth) |
| `ssh.port` | `2222` | TCP port exposed for the embedded SSH TUI server |
| `ssh.serviceType` | `ClusterIP` | Service type for SSH (`ClusterIP`, `NodePort`, or `LoadBalancer`). Creates a dedicated `-ssh` Service when different from `service.type` |
| `ssh.hostKeyPath` | `/data/ssh_host_ed25519_key` | Persistent Ed25519 host key path (auto-generated `0600` if absent) |
| `ssh.authorizedKeys` | `""` | Inline newline-separated OpenSSH public keys (or use `ssh.authorizedKeysSecretRef`) |
| `notifications.webPush.subject` | `""` | Enables native VAPID Web Push notifications when paired with `notifications.publicUrl` |
| `httpRoute.enabled` | `false` | Optional Gateway API `HTTPRoute` |
| `ingress.enabled` | `false` | Optional Kubernetes `Ingress` |
| `serviceMonitor.enabled` | `false` | Optional Prometheus `ServiceMonitor` |
| `selectorIncludesComponent` | `false` | Adds `app.kubernetes.io/component: server` to the server Deployment selector. See the selector migration below |
| `lessons` | `shadow` | Evidence-gated run lessons mode: `off`, `shadow` (measure only), or `inject` (adopted lessons) |

## Selector Migration

`selectorIncludesComponent` adds `app.kubernetes.io/component: server` to the selector of the server Deployment. That keeps `kubectl logs deploy/pantheon` and `kubectl get pods -l app.kubernetes.io/name=pantheon` away from the Restate and sub runner pods. The selector of a Deployment is immutable, so an existing install needs one migration step.

New installs set the flag to `true` from the start. An existing install first orphans its Deployment, then upgrades with the flag on. The pods keep running during the whole move and the new Deployment adopts them.

```bash
kubectl delete deployment pantheon --cascade=orphan
helm upgrade --install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 1.36.2 \
  --namespace ai \
  --set selectorIncludesComponent=true
```

## Images

- `ghcr.io/janpuc/pantheon` (control plane, embedded PWA, Restate worker)
- `ghcr.io/janpuc/pantheon-worker` (isolated build and verification worker)
- `ghcr.io/janpuc/pantheon-sub-runner` (optional subscription CLI runner sidecar)
