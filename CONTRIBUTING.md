# Contributing to Pantheon

Thanks for helping improve Pantheon. Keep pull requests focused, tested, and free of private infrastructure details.

## Prerequisites

- Go `1.27+`
- Node.js `24+` and `npm`
- Helm `4+` (or `3.17+`) for chart linting

## Local Development Workflow

1. Run Go static checks and race-enabled tests:

```bash
go vet ./...
go test -race ./...
```

2. Build the embedded PWA (outputs to `web/dist` for `go:embed`):

```bash
cd web
npm ci
npm run build
```

3. Lint the Helm chart:

```bash
helm lint charts/pantheon
```

4. Build the binaries locally:

```bash
go build ./cmd/pantheond
go build ./cmd/pantheon
go build ./cmd/pantheon-sub-runner
go build ./cmd/code-intel
```

The CLI build drops the Bubble Tea background colour probe with a Go overlay. Run `./scripts/go-overlay.sh` and pass the printed JSON with `go build -overlay` when you build `./cmd/pantheon` by hand, and keep the workspace file it writes next to that JSON.

## Code and Documentation Conventions

- Format Go code with `gofmt` and keep TypeScript/YAML/JSON consistent with `.editorconfig`.
- Never commit private hostnames, IP addresses, cluster domains, tokens, or secrets.
- Write direct, concise documentation in plain ASCII punctuation without em dashes, en dashes, semicolons, or ellipses.
- Keep `charts/pantheon/values.yaml` defaults lightweight and generic (SQLite, bundled Restate, `k8s-job` workers, optional components disabled by default).
- Add unit or integration tests for new endpoints, workflow steps, runtime drivers, quota probes, and TUI behaviors.

## Pull Request Checklist

- `go vet ./...` and `go test -race ./...` pass.
- `cd web && npm run build` succeeds cleanly when frontend files change.
- `helm lint charts/pantheon` passes when chart files change.
- New public configuration or CLI flags are documented in `README.md` or `docs/`.
- Commits follow Conventional Commits (`feat:`, `fix:`, `docs:`, `ci:`, `chore:`).
