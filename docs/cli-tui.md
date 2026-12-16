# CLI and Terminal TUI

The `pantheon` CLI is a single static Go binary built for `darwin/arm64`, `darwin/amd64`, `linux/arm64`, and `linux/amd64`. It serves two roles cleanly: an interactive terminal workspace matching the web app, and an OpenAPI 3.1 operation-driven command-line client.

## Installation Channels

All five official install channels ship identical binaries with published SHA-256 checksums and GitHub SLSA v1 build provenance attestations:

### 1. Verified Shell Installer

```bash
curl -fsSL https://pantheon.is/install.sh | sh
```

Pin a specific release tag with `PANTHEON_VERSION`:

```bash
PANTHEON_VERSION=v1.35.0 curl -fsSL https://pantheon.is/install.sh | sh
```

### 2. mise

```bash
mise use -g github:janpuc/pantheon
```

### 3. Homebrew

```bash
brew tap janpuc/pantheon https://github.com/janpuc/pantheon
brew install pantheon
```

### 4. Go Install

```bash
go install github.com/janpuc/pantheon/cmd/pantheon@latest
```

### 5. Kubernetes Control Plane (Helm OCI)

```bash
helm upgrade --install pantheon oci://ghcr.io/janpuc/charts/pantheon \
  --version 1.35.0 --namespace ai --create-namespace
```

---

## Nine First-Class Commands

`pantheon --help` intentionally stays focused on nine interactive and local-filesystem commands. Every server REST operation is served dynamically through `pantheon api`:

| Command | Purpose |
| --- | --- |
| `pantheon` | Launch the interactive terminal TUI (automatically runs `init` if unconfigured) |
| `pantheon in <project> [-p "<prompt>"]` | Mount a Space in the TUI, or run a single one-shot prompt and exit |
| `pantheon spark [--project p] [--title t] [--build] "<idea>"` | Capture a Spark into Inbox, optionally dispatching a worker build immediately |
| `pantheon push [--project p] <file>` | Upload a local file as a Pantheon artifact and print its ID and download URL |
| `pantheon pull <artifact-id> [dest]` | Download an artifact or verified worker bundle to local disk |
| `pantheon api <resource> <action> [args] [--flags]` | Call any server operation discovered live from OpenAPI 3.1 |
| `pantheon init` | Run the interactive first-run setup wizard (`~/.config/pantheon/config.toml`) |
| `pantheon config [show\|set\|use\|path]` | View masked config, update settings or keybindings, or switch profiles |
| `pantheon doctor` | Run end-to-end diagnostics against config, server, Restate, quotas, push, intelligence, and terminal |

### Shell Completions

Generate completions for `bash`, `zsh`, or `fish`:

```bash
pantheon completion zsh > "${fpath[1]}/_pantheon"
pantheon completion bash > /etc/bash_completion.d/pantheon
pantheon completion fish > ~/.config/fish/completions/pantheon.fish
```

---

## Operation-Driven `pantheon api`

Rather than maintaining dozens of hand-coded CLI subcommands that drift behind the server, `pantheon api` fetches your server's live `GET /api/v1/openapi.json` spec and turns every operation into a discoverable command with typed `--flag` bindings.

### Discovering Operations

```bash
# List every resource and action exposed by your control plane
pantheon api --list

# Inspect flags, path parameters, and JSON body schema for one operation
pantheon api runs start --help
pantheon api inbox ship --help
```

### Everyday Examples

```bash
# Check cluster status
pantheon api status get

# List waiting Inbox cards and approve one
pantheon api inbox list
pantheon api inbox decide <card-id> --choice approve

# Inspect live quota windows across pools
pantheon api models quotas

# Inspect distributed traces for a run or trace ID
pantheon api GET /api/v1/runs/<run-id>/trace
pantheon api GET /api/v1/traces/<trace-id>

# Preview the exact HTTP request without sending it
pantheon api runs start --dry-run --project-id payments-api --brief "Fix race condition"
```

### Raw HTTP Path Fallback

You can also invoke raw paths directly like `gh api`:

```bash
pantheon api GET /api/v1/status
pantheon api POST /api/v1/stream/suggest -f project_id="" -f prefix="Can we check"
```

---

## Interactive Terminal TUI Guide

Running `pantheon` (or `pantheon in <project>`) opens the full-screen terminal workspace with transparent background styling that inherits your terminal's native palette cleanly (zero hardcoded black boxes and zero runtime OSC 11 queries).

### Layout and Orientation

- **Top tab bar**: switches cleanly between two primary surfaces, `Stream` and `Forge` (with waiting count only when non-zero), plus clickable utility triggers (`Spaces`, `Quotas`, `Keys`).
- **Full-width responsive prose**: assistant Markdown wraps cleanly across your full terminal width (`width - 4` columns) without squeezing text into a narrow column.
- **Mounted Space indicator**: when inside a Space (`/in <space>`), a subtle cyan indicator above the composer displays `in <space>  (/out for global)`.
- **Two-line transparent footer**: shows current workspace scope, shortened pinned local path (when pinned), Forge ready/forging counts, active model with live pool remaining percentage and reset countdown, and key hints.

### Full Mouse Click Support

The TUI enables mouse cell motion (`Alt` + drag still selects native terminal text):

- Click top tabs (`Stream`, `Forge`) and top-right utility triggers (`Picker`, `Quotas`, `Keys`).
- Click any collapsible tool block (`▸ N actions (Ctrl+O)`) on any assistant turn in Stream to expand or collapse Code Mode traces.
- Click Forge change nodes to inspect them, switch inspector tabs (`Diff`, `Steps`, `X-Ray`), and click inline action pills (`Land`, `Undo`, `Fork`, `Freeze`, `Export`, `Clone`, `Steer`).
- Scroll smoothly with the mouse wheel, and click the composer to focus.

### Modal Composer Prefix Modes (`?` and `!`)

Typing `?` or `!` as the first character on an empty Stream composer switches composer mode cleanly without inserting literal `?` or `!` into your text:

- **Question Mode (`?`, or `Alt+F`)**: tints the prompt marker and composer hairlines warm amber (`? `). Press `Enter` to open the Ephemeral Side-Peek overlay without polluting main Stream history. Press `Backspace` on empty input or `Esc` to exit back to normal mode. Inside Side-Peek, press `Esc` to dismiss with zero trace, `p` to promote to Stream, or `s` to save to Brain memory.
- **Local Command Mode (`!`)**: tints the prompt marker and composer hairlines crimson red (`! `). Press `Enter` to run a shell command locally in your pinned workspace (or current working directory when unpinned in pure cluster mode, cancellable with `Ctrl+C`, output capped at `32 KiB`). Output renders directly in Stream and is recorded via `POST /api/v1/stream/local-cmd` so the Mouth sees the exact exit status and output on your next turn without spending an LLM turn.

### Pure Remote-First Default and Ephemeral `/local` Session Access

Pantheon is 100% remote-first and device-agnostic. Projects live exclusively on your remote Kubernetes cluster (Brain, Git workspace, worker runs, and artifacts) and are never coupled to local directories. Plain `pantheon` and `pantheon in <project>` always launch in pure remote mode with zero local directory attached.

When you want to move files in or out of your current machine during a session, toggle ephemeral local access on demand via `--local` (current working directory), `--dir <path>`, or `/local [path]` inside the TUI, and revoke it immediately anytime with `/local off`:

- **`@` fuzzy file picker**: while `/local` is active, type `@` in Stream to search `.gitignore`-filtered files in the session directory (or traverse outside with `@../`, `@~/`, or `@/`). Referenced files are SHA-256 cached and uploaded automatically via `/api/v1/artifacts`, with small UTF-8 files (`<= 32 KiB`) inlined cleanly into the Mouth turn.
- **Session-only Mouth access**: while `/local` is enabled, interactive Mouth turns (and Side-Peek) can call `local.readFile`, `local.listDir`, `local.writeFile`, and `local.exec` on that temporary local staging shelf. Background Kubernetes worker runs never touch your local machine.
- **Safe local writes and `/revert`**: `local.writeFile` writes atomically inside the active session directory after verifying SHA-256 conflict safety and snapshots previous bytes into a local undo ring. Run `/revert [path]` to restore the exact prior file anytime. Writes outside the session directory always pause for inline confirmation.
- **Read-only `local.exec` allowlist**: configure `[local] auto_allow_commands` in `~/.config/pantheon/config.toml` (defaults to `git status`, `git diff`, `git log`, `ls`, `rg`, `find`, `cat`, `head`, `tail`, `wc`, `pwd`, `which`). Non-allowlisted or chained commands pause on an inline confirmation bar above the composer.
- **One-key artifact pull (`d` or click)**: in Inbox or the Worker Inspector, press `d` (or click any listed artifact row) to pull verified diffs and build outputs straight into your current working directory without clobbering existing files.

### Sovereign Basilica Presence and Live Cluster Worker Inspector

- **Boot Arrival and Ambient Sanctuary**: on launch, the animated Sovereign Basilica renders immediately with a quiet connection status (`boot_splash` and `boot_splash_ms` under `[ui]` in `config.toml`, and any keypress or click skips it in `0ms`). Enter full-screen Ambient Sanctuary manually via `/sanctuary` (or automatically after `sanctuary_idle_seconds` of inactivity while idle), and clear the visible Stream canvas anytime with `/clear` (reloading persisted history via `/history`).
- **Live Cluster Worker Strip and Inspector (`/workers`)**: whenever cluster worker Jobs are active, a 1-line live strip appears above the Stream composer hairline and a clickable active count badge appears in the top bar. Click either, press `w` from Inbox or Projects, or run `/workers` to open the split Worker Inspector overlay with a live auto-refreshing Step Rail, inline `s` steering, `x` cancel confirmation, `d` artifact pull to cwd, and `i` jump to Inbox.

### Local Intelligence Layer (Apple Neural Engine and Remote Micro-Task Parity)

Pantheon includes a unified client-side Local Intelligence Layer designed purely for terminal UX speed, safety, and polish (never replacing frontier models for coding, Spark spikes, Brain distillation, or RLM `llm.map`):

- **macOS Apple Silicon (`darwin/arm64`)**: compiles a small in-process Swift static library directly into the `pantheon` CLI binary with weak-linked `FoundationModels.framework` (Apple Neural Engine on macOS 26+) and `Vision.framework` (macOS 15+ OCR). Zero extra daemons, zero local ports, and safe launch on older macOS versions.
- **Linux, Intel macOS, and Remote Parity**: routes the exact same capabilities transparently to your server `roles.microTask` model via `POST /api/v1/stream/suggest` (`mode: "next_step"`), `POST /api/v1/micro/classify-cmd`, `POST /api/v1/micro/triage-output`, and `POST /api/v1/micro/tab-title`, with optional local `tesseract` OCR on Linux.

Five micro-features work automatically in Stream:

1. **Streaming ghost autocomplete and empty-composer next-step chips**: streams inline completions at the cursor (`60ms` debounce on Apple Neural Engine, `300ms` on remote, instant cancel on next keystroke), warms local KV cache right after each reply, and offers a 2-5 word follow-up chip on an empty composer. Press `Tab` for the next word (or full chip when empty), `Right Arrow` or `Shift+Tab` for the full suggestion, and `Esc` to dismiss.
2. **Command safety risk badges (`read-only`, `mutating`, `destructive`)**: instant 0ms deterministic classification with concise glosses on both `[Run (y) / Deny (n)]` `local.exec` approval bars and a quiet line directly under `!` Command Mode, refined asynchronously for complex pipelines.
3. **Failed `!` command 1-line triage**: non-zero `!` commands surface a concise root-cause hint directly on the collapsed command header alongside `exit N`.
4. **Live semantic terminal tab titles**: updates OSC 0 terminal tab titles cleanly (`Pantheon / Fix SQLite Lock` or `Pantheon (2) / Fix SQLite Lock`) without middle dots, dashes, or quotes.
5. **Pre-upload screenshot OCR and secret guard**: runs local OCR on pasted or attached screenshots (`Vision.framework` on macOS, optional `tesseract` on Linux) and scans both OCR text and text/config/code files for tokens or private keys before uploading. Any match pauses with an amber `[Attach anyway (y) / Drop (n)]` bar. Clean screenshot text feeds bounded context into autocomplete.

Configure `[intelligence]` in `~/.config/pantheon/config.toml`, override with `PANTHEON_INTELLIGENCE_PROVIDER`, inspect status in `pantheon doctor`, or toggle live inside the TUI with `/intelligence` and `/suggest`.

### Force Touch Haptics and Live `/haptics` Tuning

On macOS Apple Silicon (`darwin/arm64`), Pantheon provides native in-process Force Touch tactile feedback across hover targets, clicks, wheel scroll cadence, scroll boundaries, scroll edges, and alerts. All triggers load calibrated defaults from `[haptics]` in `~/.config/pantheon/config.toml` (`off`, `light`, `medium`, or `strong` per event, plus step cadence and millisecond cooldowns) and stay completely silent on unsupported platforms.

Inspect or tune every key live without leaving the TUI:

```text
/haptics
/haptics off
/haptics on
/haptics scroll_wheel off
/haptics scroll_edge strong
/haptics scroll_every_steps 2
/haptics reset
```

Every `/haptics` edit applies immediately (with a live preview pulse when enabling a pattern on macOS) and persists directly to `~/.config/pantheon/config.toml`.

### Clipboard, Links, File Drop, and Modern Terminal Protocols

- **DEC Mode 2026 Synchronized Output**: automatically wraps frame writes on Ghostty, Kitty, WezTerm, iTerm2, Foot, and Alacritty so Sovereign Basilica animations, Oculus hairline beams, and dimmed-backdrop overlays render with zero tearing or flicker.
- **OSC 9;4 Native Tab and Taskbar Progress**: drives your terminal's native progress bar during streaming, `!` commands, file uploads, and active cluster worker runs (showing exact step percentage when known), resetting cleanly on completion, cancel, and exit.
- **OSC 99 Kitty Desktop Notifications (with OSC 9 fallback)**: sends desktop alerts with `Approve` and `Inspect` actions when a worker finishes, fails, or opens an Inbox decision gate while unfocused or in Ambient Sanctuary.
- **Kitty Graphics Inline Images (`[ui] inline_images = true`)**: renders crisp downscaled PNG thumbnails directly inside Stream turns and Inbox cards on Ghostty, Kitty, and WezTerm, automatically clearing terminal image memory on `/clear`, tab switches, and exit.
- **Zero-Poll Realtime Pulse (`/api/v1/realtime`)**: maintains one persistent SSE subscription backed by PostgreSQL `LISTEN / NOTIFY` (with automatic SQLite in-process broadcast fallback) so runs, Step Rail updates, Inbox cards, and multi-device Stream events arrive in milliseconds without background polling.
- **Zero-Install Embedded Wish SSH TUI and Git Origin**: when `PANTHEON_SSH_ADDR` and OpenSSH public keys (`PANTHEON_SSH_AUTHORIZED_KEYS` or `PANTHEON_SSH_AUTHORIZED_KEYS_FILE`) are enabled on `pantheond` (or via Helm `ssh.enabled: true`), connect directly over SSH (`ssh -p 2222 user@host`) with strict public-key-only fail-closed auth and zero local CLI install. The same SSH endpoint also serves non-PTY Git operations (`git clone ssh://user@host:2222/<space>.git`).
- **Zero-Drop BLAKE3 Blobs and Optional QUIC / Iroh**: artifacts, screenshots, and frozen checkpoints verify immutably via BLAKE3 digests (`/api/v1/blobs`) and work seamlessly over HTTP/3 QUIC, optional `Iroh` P2P replication, or embedded `tsnet`.
- **OSC 52 clipboard (`/copy` and `Alt+Y`)**: copies the latest assistant reply directly to your local clipboard even across SSH or tmux sessions.
- **OSC 8 hyperlinks**: PR URLs, live `/preview/` URLs, and artifact download links render as clickable links in supporting terminals.
- **Drag-and-drop file upload**: dropping a file path into the composer uploads it via `/api/v1/artifacts` and attaches it to the next turn.
- **OSC 7501 Program Status Protocol**: automatically emits `idle`, `working`, `done`, `blocked`, and `error` status sequences so terminals such as Rex, Ghostty, and iTerm show live tab indicators and jump directly to waiting Pantheon sessions. Override detection with `PANTHEON_PROGRAM_STATUS=1` or `0`.

### Default Keyboard Shortcuts (All Remappable)

Press `Ctrl+/` anywhere (or `?` in Forge, or `/keys`) to open the live Shortcuts Overlay, which always reflects your custom `[keybindings]` from `~/.config/pantheon/config.toml`:

| Action | Default Key | Config Key |
| --- | --- | --- |
| Command Palette (models, Spaces, commands) | `Ctrl+K` | `palette` |
| Keyboard Shortcuts Overlay | `Ctrl+/` | `help` |
| Quotas and Spend Drawer | `Ctrl+U` | `usage` |
| Toggle Code Mode Tool Traces | `Ctrl+O` | `toggle_tools` |
| Ephemeral Side-Peek | `Alt+F` | `fork_mode` |
| Switch between Stream and Forge | `Shift+Tab` or `Alt+1` / `Alt+2` | `next_tab` / `view_stream` / `view_inbox` |
| Next / Previous Tab | `Ctrl+Tab` / `Ctrl+Shift+Tab` | `next_tab` / `prev_tab` |
| Undo / Retry Last Stream Turn | `Alt+Z` / `Alt+R` | `undo` / `retry` |
| Copy Latest Reply (OSC 52) | `Alt+Y` | `copy_reply` |
| Forge Land to `main` / Atomic `jj undo` | `l` or `Enter` / `u` | Built-in Forge bindings |
| Forge Fork Here / Freeze or Resume | `f` / `z` | Built-in Forge bindings |
| Forge Export to Safe Directory / Copy Clone Command | `e` / `c` | Built-in Forge bindings |
| Forge Toggle AST vs Raw Diff | `v` | Built-in Forge bindings |
| Forge Inspector Tabs (`Diff` / `Steps` / `X-Ray`) | `1` / `2` / `3` or click | Built-in Forge bindings |
| Forge Queue Steer / Steer Now | `s` / `S` | Built-in Forge bindings |
| Jump to Top / Bottom of Stream | `Home` / `End` | `scroll_top` / `scroll_bottom` |

### Two-Surface TUI and The Forge

The TUI top bar focuses on two primary surfaces: **Stream** and **Forge** (`Φ Pantheon  │  Stream   Forge`), paired with `^K` Picker, `^U` Quotas, and `^/` Keys. Press `Shift+Tab` to toggle directly between Stream and Forge.

- **Living Change Graph (left pane):** renders directed Jujutsu and Git changes with Unicode topology rails (`│`, `├`, `╰`, and `◇` diamond forks for parallel or racing changes), live status glyphs (pulsing cyan `»` while forging, warm amber `◆` when ready or waiting at a gate, emerald `✓` when landed, cyan `❄` when frozen at `0 B` RAM, crimson `⊘` on conflict or abandon), `+A -R` diff stats, and `AST` or `fmt-only` churn badges.
- **Contextual Living Inspector (right pane):** organizes live inspection into three tabs: **Diff** (`difftastic` syntax-aware AST diff with `v` toggling AST vs Raw diff), **Steps** (live auto-updating Step Rail with `s` to queue a steer for the next turn and `S` to steer immediately), and **X-Ray** (live Landlock and Tetragon kernel telemetry for execs, writes, and blocked calls). Action bindings let you press `l` (or `Enter`) to Land onto `main`, `u` for atomic `jj undo` rollback, `f` to Fork Here into a parallel sibling change, `z` to Freeze with a CRIU + `jj` BLAKE3 checkpoint or Resume, `e` to Export files to a safe local directory, and `c` to Copy the Space `git clone` command via OSC 52. Inline Kitty Graphics screenshots and clickable `/preview/<id>/` links appear directly in the inspector when attached.
- **Spaces switching:** open `Ctrl+K` or run `/in <space>` to switch or auto-create a Space with its own built-in bare Git origin at `/git/<space>.git`. Legacy `/inbox`, `/workers`, and `/projects` slash commands remain available.

### External MCP Provider (`pantheon mcp`)

Connect external editors and agents such as Claude Desktop, Cursor, Pi, Codex, and Antigravity directly to your Pantheon control plane over stdio:

```json
{
  "mcpServers": {
    "pantheon": {
      "command": "pantheon",
      "args": ["mcp"]
    }
  }
}
```

`pantheon mcp` reads your server URL and bearer token from `~/.config/pantheon/config.toml` (or `PANTHEON_URL` and `PANTHEON_TOKEN`) and bridges JSON-RPC over stdio to `/mcp/workspace` by default. Pass `--endpoint /mcp` to expose only the 2 lean Code Mode tools (`discover_apis` and `execute_code`).

