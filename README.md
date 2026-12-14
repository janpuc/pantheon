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
  <a href="#the-pantheon-architecture">Architecture</a> ·
  <a href="#quickstart-with-helm">Helm Quickstart</a> ·
  <a href="#documentation">Docs</a>
</p>

<p>
  <strong>Pantheon is for you.</strong> A self-hosted Kubernetes AI operating system uniting your models, official subscription CLIs, compiled memory, and durable Restate workflows behind one Go control plane, terminal TUI, and iOS-ready PWA.
</p>

</div>

---

- **Pantheon is one council.** Every API model and official subscription CLI (`agy`, `pi`, `claude`, `codex`) stands behind one control plane with identical tools, transparent 5-role routing, and live quota awareness.
- **Pantheon is one memory.** Decisions, constraints, and multi-repo project context are compiled into durable, cache-stable memory packets shared across every session and device.
- **Pantheon is durable.** Restate journals every workflow and Human Gate across restarts, while isolated non-root Kubernetes workers verify code with deterministic sensors before shipping Pull Requests.
- **Pantheon is visible.** Live Step Rails, token speeds, routing reasons, and mid-run steering keep every foreground turn and background worker open to inspection.
- **Pantheon is for you.** One single Go control plane (`pantheond`), one Cyber-Roman terminal TUI (`pantheon`), and one iOS-ready PWA (`Inbox`, `Stream`, `Projects`) running on your own cluster.

## The Pantheon Architecture

Pantheon separates foreground voice, compiled long-term memory, and durable background execution into three distinct organs guided by a 5-role Council:

- **The Mouth (Foreground Stream and Code Mode):** Low-latency streaming chat (`AG-UI SSE` and `ACP JSON-RPC`) backed by Universal 2-Tool Code Mode (`discover_apis` + `execute_code`) inside an isolated QuickJS-WASM sandbox (`wazero`) with recursive `llm.query`/`llm.map` fan-out, cross-project recall helpers, and SSRF-hardened `web.fetch`/`web.search`.
- **The Brain (Compiled Durable Memory):** SQLite (default) or PostgreSQL + `pgvector` storing append-only WAL events, typed claims (`retain`, `recall`, `reflect`), hybrid lexical + vector + cross-encoder reranking, multi-repo project manifests with transactional `Split Project`, invisible background auto-compaction, and cache-stable Compiled Context packets under 12,000 tokens.
- **The Hands (Restate Durable Workflows and Hardened Workers):** `Restate 1.8` journals `ProjectObject`, `RunWorkflow`, `HumanGateWorkflow`, and `MomentumScheduler` across restarts. Non-root `k8s-job` workers (`UID 1000`, `readOnlyRootFilesystem`, RWO `PodAffinity` tool cache) auto-sync `AGENTS.md`/`CLAUDE.md`/`SKILL.md`, run multi-language auto-sensors (`go`, `npm`, `pytest`, `cargo`, `make`, static web), enforce a 3-strike loop breaker, and ship verified bundles directly to GitHub Pull Requests after passing a deterministic pre-PR secret scan.
- **The Council (5 Work Roles and Personal Scoreboard):** Configure 5 roles globally or per project (`chat` strictly pinned and never silently swapped, `code` quota-aware failover across included subscriptions at >=90% used, `fast` cloud-flash-first with `local/qwen3-1.7b` narrowed to micro-tasks like Spark title generation, `deep` for `/deep` and strike-2 escalation, and `review` strictly opt-in for cross-family blocker audits). Every role carries bound reasoning effort (`fast=low`, `chat/code/review=high`, `deep=max`) and feeds `/api/v1/scoreboard`.

```mermaid
flowchart TB
    User["Operator (iOS PWA / Browser / pantheon TUI)"] -->|"HTTPS + OIDC or Bearer"| ControlPlane["pantheond (Go Control Plane)"]

    subgraph Mouth["The Mouth (Stream, Code Mode, Preview)"]
        ControlPlane -->|"AG-UI SSE / ACP"| Stream["Stream, /in project, ? side-fork, A/B Compare"]
        ControlPlane -->|"StreamableHTTP /mcp"| CodeMode["QuickJS-WASM Code Mode + RLM + SSRF-Safe Web"]
        ControlPlane -->|"Sandboxed CSP"| Preview["Live /preview/<run>/ Static Bundle Proxy"]
    end

    subgraph Council["The Council (5 Roles, Zero OAuth Proxying)"]
        ControlPlane -->|"OpenAI API"| Gateway["LLM + MCP Gateway"]
        ControlPlane -->|"Bearer HTTP"| SubRunner["pantheon-sub-runner (Optional PVC: agy, pi, claude, codex)"]
        SubRunner -->|"pantheon-codemode MCP"| CodeMode
    end

    subgraph Brain["The Brain (Compiled Memory)"]
        ControlPlane --> DB["SQLite or PostgreSQL + pgvector"]
        ControlPlane --> Compact["Hybrid Recall + Auto-Compactor + Multi-Repo Split"]
    end

    subgraph Hands["The Hands (Restate + Hardened Workers)"]
        ControlPlane <-->|"HTTP/2 h2c"| Restate["Restate 1.8 (ProjectObject, RunWorkflow, HumanGate, Momentum)"]
        ControlPlane -->|"Pod exec + Auto-Sensors"| Workers["Non-Root k8s-job Workers (AGENTS.md sync, mise cache)"]
        ControlPlane -->|"Pre-PR Secret Scan"| GitShip["GitHub Pull Request Shipper"]
    end
```

## Pantheon-Native Superpowers

- **Zero-Black-Box Step Rail and Mid-Run Steering:** Live `RUN_STEP_STARTED`, `RUN_STEP_PROGRESS`, and `RUN_STEP_DONE` events render on a vertical Step Rail in both PWA and TUI alongside a 1-line `Now Running` bar (hidden when idle). Inject steering notes mid-run via `POST /api/v1/runs/{id}/steer`, `/steer`, or the inline Step Rail input.
- **Approve & Ship PRs with Pre-PR Secret Scan:** Run `POST /api/v1/inbox/{id}/ship`, `pantheon ship <task-id>`, or click `Ship PR` in Inbox to scan every file for keys/tokens, commit onto a branch via the GitHub Git Data API, and open a Pull Request with sensor and audit summaries.
- **Native iOS Web Push (VAPID RFC 8291/8292):** Pure-Go Web Push with auto-generated persistent P-256 VAPID keys, `/sw.js`, and a one-tap `Enable Push` toggle in the PWA drawer so iOS Home Screen installs and desktop browsers receive Human Gate and build alerts directly without third-party relays.
- **Watch & Wake Conditions:** Park any project with a `wake_condition` (`after:24h`, `inbox_clear`, or `url:https://example.com/ready`). Pantheon evaluates conditions automatically and wakes projects back to `shaping` with an Inbox card.
- **Opt-In Spare-Quota Harvesting:** Disabled by default (`GET/PUT /api/v1/superpowers/harvest`). When enabled, Pantheon checks expiring 5h/weekly pools near reset (never touching pinned `chat` headroom) to run low-priority Brain compaction and maintenance tasks.
- **Live `/preview/<run>/` Proxy:** Open verified web builds directly in a sandboxed browser tab at `/preview/<run-id>/` from Inbox or Step Rail.
- **Opt-In Best-of-2 Races:** Trigger `POST /api/v1/runs/race` or `pantheon race --project <id> "<brief>"` to run two distinct models in parallel and promote the first sensor-passing build while recording Scoreboard wins.

## Install the CLI and TUI

The single static `pantheon` binary includes the full Cyber-Roman Bubble Tea TUI (full mouse clicks on tabs, utility triggers, Inbox action pills, Projects/Runs rows, and collapsible Stream tool blocks, remappable `[keybindings]` with live `/bind`, `Ctrl+/` / `?` / `/keys` Shortcuts overlay, `Ctrl+K` Command Picker, OSC 7501 Program Status Protocol, terminal progress bars, and OSC 8 artifact links):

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
pantheon completion fish > ~/.config/fish/completions/pantheon.fish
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

[keybindings]
palette = "ctrl+k"
help = "ctrl+/"
usage = "ctrl+u"
toggle_tools = "ctrl+o"
fork_mode = "alt+f"
view_stream = "alt+1"
view_inbox = "alt+2"
view_projects = "alt+3"
approve = "a"
iterate = "i"
park = "p"
audit = "u"
cancel_run = "c"
scroll_top = "home"
scroll_bottom = "end"
```

## Quickstart with Helm

Install the OCI Helm chart with lightweight defaults (`sqlite`, bundled `Restate`, `k8s-job` workers):

```bash
helm install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 1.5.0 \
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
- **GitHub PR Shipping:** Set `git.tokenSecretRef` pointing to a Secret holding a scoped GitHub token so `Ship PR` opens Pull Requests directly from verified Inbox bundles.
- **Shared Worker Tool Cache (`worker.toolCache.enabled=true`):** Provisions a persistent PVC mounted at `/opt/tool-cache` (`GOMODCACHE`, `GOCACHE`, `MISE_DATA_DIR`) with automatic `PodAffinity` co-location for zero `Multi-Attach` failures.
- **OIDC Authentication:** Set `auth.mode=oidc` with `auth.oidc.issuerUrl`, `auth.oidc.redirectUrl`, and `auth.oidc.credentialsSecretRef` for browser/PWA login alongside Bearer API tokens for the CLI.

## Optional Subscription CLI Runner

Enable `subscriptionRunner.enabled=true` and list `sub/*` models under `subscriptionRunner.models` to deploy an isolated Debian glibc `pantheon-sub-runner` Deployment backed by a persistent `1Gi` auth PVC carrying official `pi`, `claude`, and `codex` CLIs (plus optional `agy` on the persistent PVC). All subscription engines connect back to `pantheon-codemode` over StreamableHTTP MCP with zero OAuth token proxying:

```bash
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login pi
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login claude
kubectl -n ai exec -it deploy/pantheon-sub-runner -- pantheon-login codex
```

Check live login state and resilient fault-isolated quota probes from the PWA, `GET /api/v1/auth/subscriptions`, `pantheon subs`, or `pantheon doctor`.

## CLI Command Reference

```bash
pantheon                          # Open interactive Cyber-Roman TUI
pantheon init                     # Interactive XDG config.toml setup
pantheon profile list             # Manage named server profiles (--profile <name>)
pantheon config show              # Inspect config.toml and [keybindings]
pantheon config set keybindings.palette ctrl+p # Remap a TUI shortcut
pantheon doctor                   # Verify health, auth, Restate, SubCLIs, quotas, push, TTY
pantheon status                   # Show server health, voice, quotas, and spend savings
pantheon policy                   # Inspect 5-role model policy
pantheon scoreboard               # Show pass rate, steps, tok/s, TTFT, wins, savings
pantheon tanks refresh            # Trigger on-demand quota probe refresh
pantheon spark --title demo "Build a Go todo service with tests"
pantheon run --project demo --repo https://github.com/org/repo.git --wait "Add tests"
pantheon race --project demo "Build a clean CLI parser"
pantheon steps <run-id>           # Inspect vertical Step Rail
pantheon steer <run-id> "Keep dependencies minimal"
pantheon audit <inbox-task-id>    # Opt-in cross-family blocker audit
pantheon ship <inbox-task-id>     # Pre-PR secret scan and open GitHub PR
pantheon wake                     # Evaluate Watch & Wake conditions
pantheon harvest                  # Inspect or enable opt-in Spare-Quota Harvesting
pantheon push --project demo ./report.csv
pantheon pull artifact://<id>
pantheon inbox
pantheon decide 1 approve
pantheon in demo
pantheon fork "What is the current cluster status?"
pantheon compare gemini/gemini-3.5-flash-lite local/qwen3-1.7b "Summarize Go concurrency"
pantheon recall "shared worker tool cache"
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

- [Architecture](docs/architecture.md)
- [Quickstart and Configuration](docs/quickstart.md)
- [Contributing](CONTRIBUTING.md)
- [Security Policy](SECURITY.md)
- [Repository Rules](AGENTS.md)

## License

Apache-2.0. See [LICENSE](LICENSE).
