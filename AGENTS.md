# Pantheon Repository Rules

1. Keep this repository public and clean. Never commit private domains, LAN IP addresses, cluster credentials, kubeconfigs, API keys, or personal notes.
2. Never add unofficial consumer OAuth token proxies. Support official API gateways (`api`), unmodified ACP CLIs (`acp`), and headless `pi --mode rpc --no-builtin-tools --no-session` (`pi-rpc`), all sharing `pantheon-codemode` MCP.
3. Enforce the deterministic hard-deny guard in Go (`internal/router/guard.go`). Never bypass secret redaction or destructive command checks.
4. Keep prose clear and concise with no em dashes, no en dashes, no semicolons, and no ellipses.
5. Run `go vet ./...`, `go test -race ./...`, `npm run build` inside `web/`, and `helm lint charts/pantheon` before pushing changes.
