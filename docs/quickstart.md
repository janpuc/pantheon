# Pantheon Quickstart

## Local Development

Build the embedded PWA and run `pantheond` with local SQLite storage:

```bash
make build
PANTHEON_DB_DRIVER=sqlite \
PANTHEON_DB_DSN=/tmp/pantheon.db \
PANTHEON_ARTIFACT_DIR=/tmp/pantheon-artifacts \
PANTHEON_AUTH_MODE=token \
PANTHEON_AUTH_TOKEN=dev-token \
PANTHEON_LLM_URL=http://localhost:8080/v1 \
./bin/pantheond
```

Open `http://localhost:8080` and sign in with `dev-token`, or connect with `./bin/pantheon`.

## Kubernetes Production Deployment

For high availability on Kubernetes:

1. Point `database.driver` to `postgres` and reference your CloudNativePG or external Postgres URI secret in `database.dsnSecretRef`.
2. Point `gateway.llmUrl` and `gateway.mcpBaseUrl` at your `agentgateway` service and supply the client key secret in `gateway.apiKeySecretRef`.
3. Optionally enable OIDC (`auth.mode: oidc`) with your OIDC issuer URL and client credentials secret.
4. Enable `httpRoute.enabled: true` and `serviceMonitor.enabled: true` to integrate with Gateway API and kube-prometheus-stack.

See `charts/pantheon/values.yaml` for every configurable option.
