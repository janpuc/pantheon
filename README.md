<div align="center">

<a href="https://pantheon.is">
  <img src="docs/banner.jpg" alt="Pantheon (pantheon.is)" width="100%" />
</a>

[![CI](https://img.shields.io/github/actions/workflow/status/janpuc/pantheon/ci.yaml?branch=main&style=flat&label=CI)](https://github.com/janpuc/pantheon/actions/workflows/ci.yaml)
[![Release](https://img.shields.io/github/v/release/janpuc/pantheon?style=flat&label=Release)](https://github.com/janpuc/pantheon/releases/latest)
[![License](https://img.shields.io/github/license/janpuc/pantheon?style=flat&label=License)](LICENSE)
[![Go](https://img.shields.io/github/go-mod/go-version/janpuc/pantheon?style=flat&label=Go)](go.mod)

<p>
  <a href="https://pantheon.is"><strong>pantheon.is</strong></a> ·
  <a href="#install-the-cli-and-tui">Quick Install</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#quickstart-with-helm">Helm Quickstart</a> ·
  <a href="#documentation">Docs</a>
</p>

<p>
  <strong>Pantheon is for you.</strong> Pantheon v2.0.0 is a self-hosted Kubernetes AI operating system uniting your models, official subscription CLIs, compiled memory, and a unified durable Agent loop behind one Go control plane, terminal TUI, and iOS-ready PWA.
</p>

</div>

---

- **Pantheon is every mind, one roof.** Every API model and official subscription CLI (`agy`, `pi`, `claude`, `codex`) stands behind one control plane with identical tools, declarative 5-role routing, and live quota awareness.
- **Pantheon is a brain that endures.** Decisions, constraints, repository rules (`AGENTS.md`, `SKILL.md`), and multi-repo project context are compiled into durable memory shared across every session and device.
- **Pantheon is hands that outlast the night.** A commit-ordered event log with Restate durability journals every workflow and pending decision across restarts, while isolated non-root Kubernetes workers verify code with deterministic checks before a change is landed.
- **Pantheon is a self-evolving OS.** Pantheon v2.0.0 adds per-Space MCP route allowlists, cross-Space `fork`, Overnight Cook with Morning Reveal and Myth Hunter, honest friction metrics from the event log, hard RSI path locks, a sealed Pantheon versus Pi bench, and an optional `hermes` remote Mac worker queue.
- **Pantheon is one voice, nothing hidden.** Live Step Rails, token speeds, routing reasons, inline ghost text, and mid-run steering keep every foreground turn and background worker open to inspection.
- **Pantheon is yours, on your metal.** One Apache-2.0 Go control plane (`pantheond`), zero telemetry, and verifiable SLSA v1 build provenance running on your own cluster.
- **Pantheon is for you.** One terminal TUI (`pantheon`), one iOS-ready Stream workspace, and one OpenAPI 3.1 CLI united under a single roof.

## Architecture

Every piece of Pantheon plays one clear physical role inside your cluster. Full protocol and runtime specifications live in [docs/architecture.md](docs/architecture.md).

- **The Brain (`pantheond`, Memory, Durable state):** Remembers every project across sessions with hybrid vector and full-text recall (`SQLite` or `PostgreSQL + pgvector`), journals every workflow step in Restate, and routes each of the 5 work roles (`chat`, `code`, `fast`, `deep`, `review`, plus `microTask`) under one declarative policy.
- **The Mouth (Stream):** One conversation across phone, browser and terminal. Mount a Space with `/in`, ask a question or request a file change. Stream reports the work and its result. Forge history is available on demand.
- **The Hands (`k8s-job` workers, Code Mode, Subscriptions):** Executes real work inside isolated non-root containers and a 64 MiB QuickJS-WASM sandbox, syncs `AGENTS.md` and `SKILL.md` automatically, runs multi-language checks, breaks stuck loops, serves authenticated `/preview/<run>/` apps, and lands verified changes on the Space main branch.

Live loop: `Ask in Stream -> Answer directly or build in a worker -> Deliver to the Space -> Report in Stream`.

```mermaid
flowchart TB
    User["Operator (iOS PWA / Browser / pantheon TUI)"] -->|"HTTPS + OIDC or Token"| ControlPlane["pantheond (Go Control Plane)"]

    subgraph Mouth["The Mouth (Stream, Sandbox, Preview)"]
        ControlPlane -->|"Streaming API"| Stream["Stream, /in project, ? quick question, A/B Compare"]
        ControlPlane -->|"MCP Tools"| Sandbox["Sandboxed Script Engine + Parallel Sub-Queries + Safe Web"]
        ControlPlane -->|"Sandboxed Proxy"| Preview["Live /preview/<run>/ Static Bundle Proxy"]
    end

    subgraph Council["The Council (5 Roles, Zero OAuth Proxying)"]
        ControlPlane -->|"API Gateway"| Gateway["LLM + MCP Gateway"]
        ControlPlane -->|"Bearer HTTP"| SubRunner["pantheon-sub-runner (Optional PVC: agy, pi, claude, codex)"]
        SubRunner -->|"MCP"| Sandbox
    end

    subgraph Brain["The Brain (Compiled Memory)"]
        ControlPlane --> DB["SQLite or PostgreSQL + pgvector"]
        ControlPlane --> Compact["Hybrid Recall + Auto-Compactor + Multi-Repo Split"]
    end

    subgraph Hands["The Hands (Restate + Isolated Workers)"]
        ControlPlane <-->|"Durable RPC"| Restate["Restate 1.8 (ProjectObject, RunWorkflow, HumanGate, Momentum)"]
        ControlPlane -->|"Checks + Auto-Sync"| Workers["Non-Root Kubernetes Workers (AGENTS.md sync, mise cache)"]
        ControlPlane -->|"Secret Scan"| GitShip["Optional Remote Mirror"]
    end
```

## Capabilities

- **Stream Glass Pane and Readable Agents:** One Stream surface across TUI and PWA powered by the commit-ordered event log, with readable Agent names, In and Out dives, Where-We-Are Space cards, and live `agent.step` streaming from every worker and remote Mac job.
- **Per-Space MCP Routes and Cross-Space Fork:** Configure `allowed_mcp_routes` and `mcp_routes_configured` per Space with `PUT /api/v1/projects/{id}/mcp-routes` or `PATCH /api/v1/projects/{id}`. The `code` sandbox and telemetry tools enforce the allowlist, and the `fork` tool spawns a child Agent bound to another Space's Brain packet, repositories, and MCP scope.
- **Overnight Cook, Morning Reveal, and Myth Hunter:** Bounded background iterations on `background_allowed` spare quota produce one calm Morning Reveal card. The low-priority Myth Hunter scouts scoreboard stats, honest friction metrics, and live Spaces and tucks at most one deduplicated discovery into the next reveal.
- **Honest Friction and Sealed Bench:** `GET /api/v1/rsi/metrics` computes forced friction and outcome metrics read only from durable state. Voluntary watching and Play steering are never penalized, protected self-evolution paths are locked in Go before land or publish, and `tools/rsi --suite=bench` gates candidate changes against a Pi yardstick with Pareto scoring and a two-sigma noise band.
- **Optional Remote Mac Worker (`hermes`):** Queue jobs with `/api/v1/remote-workers/jobs` and run `pantheon worker --name hermes --builds-dir ~/Builds` to claim, validate, execute, and stream results into the same Agent row.
- **Live Step Rail and Mid-Run Steering:** Every background worker step streams live onto a vertical Step Rail in both the PWA and TUI alongside a compact `Now Running` bar (hidden when idle). Inject steering notes mid-run via `POST /api/v1/runs/{id}/steer`, `/steer`, or the inline Step Rail input.
- **Deliver and Undo:** Verified changes land by default. A Space can opt into manual review. Failed verification leaves a draft with the reason. Undo from history uses a new revert commit when the Space mirrors a remote.
- **Native iOS and Desktop Push:** One-tap notifications when a build needs your decision, built in with zero third-party relays.
- **Wake Conditions:** Park any Space with a wake condition (`after:24h`, `always`, `url:<url>`, or `inbox_clear`). Pantheon evaluates the conditions automatically and wakes the Space back to `idea`.
- **Opt-In Spare-Quota Harvesting:** Disabled by default. When enabled, Pantheon checks expiring quota windows near reset (never touching pinned `chat` headroom) to run low-priority memory compaction and maintenance tasks.
- **Live `/preview/<run>/` Proxy:** Open verified web builds directly in a sandboxed browser tab from the change in the Forge or from the Step Rail.
- **Race Two Models:** Trigger `pantheon api runs race --project-id <id> --brief "<brief>"` or open Compare in the PWA to run two distinct models in parallel and promote the first passing build while recording Scoreboard wins.

## Install the CLI and TUI

The single static `pantheon` binary includes an interactive Stream workspace with Forge change history, remappable `[keybindings]`, shortcuts and settings (`F1`), a Picker (`Ctrl+P`), OSC 7501 status, and OSC 8 artifact links:

### With `mise`

```bash
mise use -g github:janpuc/pantheon
```

### With Homebrew

```bash
# Option A: tap directly from this repository
brew tap janpuc/pantheon https://github.com/janpuc/pantheon
brew install pantheon

# Option B: install directly from the latest release formula asset
brew install --formula https://github.com/janpuc/pantheon/releases/latest/download/pantheon.rb
```

The formula lives at [Formula/pantheon.rb](Formula/pantheon.rb) and is also attached to every GitHub Release with SHA-256 checksums and bash, zsh, and fish completions.

### With `go install`

```bash
go install github.com/janpuc/pantheon/cmd/pantheon@latest
```

### Verified One-Line Installer (`curl | sh`)

```sh
curl -fsSL https://raw.githubusercontent.com/janpuc/pantheon/main/scripts/install.sh | sh
```

Supports `darwin/arm64`, `darwin/amd64`, `linux/amd64`, and `linux/arm64`, verifies SHA-256 against `checksums.txt`, and installs to `~/.local/bin/pantheon` (override with `PANTHEON_INSTALL_DIR` or `PANTHEON_VERSION`).

### Shell Completions and Onboarding

```bash
pantheon init
pantheon doctor

# Generate shell completions (bash, zsh, or fish)
pantheon config completion fish > ~/.config/fish/completions/pantheon.fish
```

User settings, named server profiles (`--profile <name>` or `PANTHEON_PROFILE`), and remappable TUI shortcuts live at `~/.config/pantheon/config.toml` (respecting `$XDG_CONFIG_HOME`). Remap live inside the TUI with `/bind <action> <key>` or from the CLI with `pantheon config set keybindings.<action> <key>`:

```toml
server_url = "https://pantheon.example.com"
token = "your-operator-token"
theme = "dark"
default_profile = "home"

[profiles.home]
server_url = "https://pantheon.example.com"
token = "your-operator-token"
theme = "dark"

[project_dirs]
payments-api = "~/Dev/payments-api"

[local]
auto_allow_commands = ["git status", "git diff", "git log", "ls", "rg", "find", "cat", "head", "tail", "wc", "pwd", "which"]

[keybindings]
palette = "ctrl+p"
models = "ctrl+l"
usage = "alt+u,ctrl+g"
help = "f1,ctrl+/"
fork_mode = "alt+/"
toggle_tools = "ctrl+o"
scroll_top = "ctrl+home"
scroll_bottom = "ctrl+end"
undo = "alt+z"
retry = "alt+r"
copy_reply = "alt+y"
```

## Quickstart with Helm

Install the OCI Helm chart with lightweight defaults (`sqlite`, bundled `Restate`, `k8s-job` workers):

```bash
helm install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 1.36.2 \
  --namespace ai \
  --create-namespace \
  --set gateway.llmUrl=http://agentgateway.ai.svc.cluster.local:8080/v1 \
  --set gateway.mcpBaseUrl=http://agentgateway.ai.svc.cluster.local:8081 \
  --set gateway.apiKeySecretRef.name=gateway-client-token \
  --set gateway.apiKeySecretRef.key=token \
  --set auth.mode=token \
  --set auth.tokenSecretRef.name=pantheon-auth \
  --set auth.tokenSecretRef.key=token
```

### Production Values Highlights

- **PostgreSQL + pgvector:** Set `database.driver=postgres` and `database.dsnSecretRef`, plus `brain.embedUrl` and `brain.rerankUrl` for hybrid vector recall and reranking.
- **Optional Remote Mirror:** Set `git.tokenSecretRef` pointing to a Secret holding a scoped forge token so a landed change is mirrored to your remote repository.
- **Shared Worker Tool Cache (`worker.toolCache.enabled=true`):** Provisions a persistent PVC mounted at `/opt/tool-cache` (`GOMODCACHE`, `GOCACHE`, `MISE_DATA_DIR`) with automatic `PodAffinity` co-location for zero `Multi-Attach` failures.
- **OIDC Authentication:** Set `auth.mode=oidc` with `auth.oidc.issuerUrl`, `auth.oidc.redirectUrl`, and `auth.oidc.credentialsSecretRef` for browser/PWA login alongside Bearer API tokens for the CLI.

## Optional Subscription CLI Runner

Enable `subscriptionRunner.enabled=true` and list `sub/*` models under `subscriptionRunner.models` to deploy an isolated Debian glibc `pantheon-sub-runner` Deployment backed by a persistent `1Gi` auth PVC carrying official `pi`, `claude`, and `codex` CLIs (plus optional `agy` on the persistent PVC). All subscription engines connect back to `pantheon-codemode` over StreamableHTTP MCP with zero OAuth token proxying:

```bash
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login pi
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login claude
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login codex
```

Check live login state and resilient fault-isolated quota probes from the PWA, `pantheon api auth subscriptions`, or `pantheon doctor`.

## CLI Command Reference

```bash
pantheon                          # Open interactive TUI
pantheon in <project> [-p "<prompt>"]  # Open a project in TUI (or run one prompt)
pantheon spark [--build] "<idea>" # Capture an idea and optionally start a build
pantheon push [--project p] <f>   # Upload a local file
pantheon pull <id> [dest]         # Download an artifact
pantheon api [resource action]    # Call any API operation dynamically from OpenAPI 3.1
pantheon worker --name hermes --builds-dir ~/Builds --once  # Run one queued remote worker job
pantheon init                     # Interactive XDG config.toml setup
pantheon config <show|set|reset-keybindings|profile|completion>
pantheon doctor                   # Verify server, auth, quotas, and push
```

Every server operation is dynamically driven by `/api/v1/openapi.json` (browse interactively at `/api/docs` or read [docs/api.md](docs/api.md)):

```bash
pantheon api
pantheon api runs steer <id> --message "Keep it minimal"
pantheon api forge decide <change-id> --choice approve
pantheon api harvest set --enabled true
```

## End-to-End Smoke Test

```bash
export PANTHEON_URL="https://pantheon.example.com"
export PANTHEON_TOKEN="your-operator-token"
./scripts/smoke-test.sh
```

## Build Provenance Attestations

Every tagged GitHub Release signs SLSA build provenance attestations (`actions/attest-build-provenance`) for all published CLI binaries and multi-arch GHCR container images. Verify any binary or image with `gh attestation verify`.

## Documentation

- [HTTP API Reference](docs/api.md)
- [Architecture](docs/architecture.md)
- [Quickstart and Configuration](docs/quickstart.md)
- [Contributing](CONTRIBUTING.md)
- [Security Policy](SECURITY.md)
- [Repository Rules](AGENTS.md)

## License

Apache-2.0. See [LICENSE](LICENSE).
