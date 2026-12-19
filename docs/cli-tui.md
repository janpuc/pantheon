# CLI and Terminal TUI

The `pantheon` CLI is a single static Go binary built for `darwin/arm64`, `darwin/amd64`, `linux/arm64`, and `linux/amd64`. It serves two roles cleanly: an interactive Stream workspace and an OpenAPI 3.1 operation-driven command-line client.

Mount a Space with `/in <space>`. Ask questions and request file changes without leaving the Stream. Verified changes ship by default. Review mode is an explicit Space setting.

The Stream is the only surface. Work you ask for shows up in the conversation as one card with its state, the current step and the evidence. `Enter` on a card opens its agent as a read only transcript, and `u` undoes landed work.

## Installation Channels

All five official install channels ship identical binaries with published SHA-256 checksums and GitHub SLSA v1 build provenance attestations:

### 1. Verified Shell Installer

```bash
curl -fsSL https://pantheon.is/install.sh | sh
```

Pin a specific release tag with `PANTHEON_VERSION`:

```bash
PANTHEON_VERSION=v2.6.0 curl -fsSL https://pantheon.is/install.sh | sh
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
  --version 2.6.0 --namespace ai --create-namespace
```

---

## The CLI Commands

`pantheon --help` stays focused. Every server REST operation is served dynamically through `pantheon api`:

| Command | Purpose |
| --- | --- |
| `pantheon` | Launch the interactive terminal TUI (automatically runs `init` if unconfigured) |
| `pantheon in <space> [-p "<prompt>"]` | Mount a Space in the TUI, or run a single one-shot prompt and exit |
| `pantheon spark [--project p] [--title t] [--build] "<idea>"` | Capture an idea as a task, optionally dispatching a build immediately |
| `pantheon push [--project p] <file>` | Upload a local file as a Pantheon artifact and print its ID and download URL |
| `pantheon pull <artifact-id> [dest]` | Download an artifact or verified worker bundle to local disk |
| `pantheon api <resource> <action> [args] [--flags]` | Call any server operation discovered live from OpenAPI 3.1 |
| `pantheon mcp [--endpoint /mcp]` | Serve the workspace MCP bridge over stdio for external editors and agents |
| `pantheon init` | Create `~/.config/pantheon/config.toml` and the token file once |
| `pantheon config show\|edit` | Show effective values with their source, or open the file in `$EDITOR` |
| `pantheon keys [--check\|--toml]` | Show the effective key map, check it, or print the defaults |
| `pantheon spot -q "<query>" [file]` | Highlight the lines of a file or stdin most relevant to a query |
| `pantheon doctor` | Run end-to-end diagnostics against config, server, quotas, push, intelligence, and terminal |
| `pantheon completion <shell>` | Print a bash, zsh or fish completion script |

### Shell Completions

Generate completions for `bash`, `zsh`, or `fish`:

```bash
pantheon completion zsh > "${fpath[1]}/_pantheon"
pantheon completion bash > /etc/bash_completion.d/pantheon
pantheon completion fish > ~/.config/pantheon/completions/pantheon.fish
```

---

## Operation-Driven `pantheon api`

Rather than maintaining dozens of hand-coded CLI subcommands that drift behind the server, `pantheon api` fetches your server's live `GET /api/v1/openapi.json` spec and turns every operation into a discoverable command with typed `--flag` bindings.

### Discovering Operations

```bash
# List every resource and action exposed by your control plane
pantheon api --list

# Inspect flags, path parameters, and JSON body schema for one operation
pantheon api runs steer --help
pantheon api forge decide --help
```

### Everyday Examples

```bash
# Check cluster status
pantheon api status get

# Inspect changes and resolve a legacy decision if one exists
pantheon api forge list
pantheon api forge decide <change-id> --choice approve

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

## The Terminal Workspace

Running `pantheon` (or `pantheon in <space>`) opens the full-screen terminal workspace. It works like a chat app you already know: you are always in one chat, you open things over it, and Esc closes them.

### One model

- **Where you are** is the chat your message goes to: the Stream or one Space. It changes only when you ask, with `Ctrl+P`, `/in`, `/out` or in words such as "go to clock". Esc never changes it.
- **What is open** sits over that chat: the picker, a question, a highlighted card, an agent. Esc closes exactly one. Enough Escs always end at the composer on the newest message.
- **Letters type** whenever you can see the composer. Single letter keys exist only where the composer is gone, in an open question or an agent.
- **Tab** goes to the next thing you can act on: open questions first, then work cards from the newest. It never stops on chat text. **Enter** opens or sends.

### What you see

- **Header**: the name of the Stream or the Space, and on the right only what is off screen, such as `○ 1 working` or `◆ 1 in garden`.
- **Your turns** have a cyan bar. Replies are plain text. Work is a card. A question has an amber `◆`.
- **Work cards** show what was asked with the change number and state, what happens now in plain words ("Editing index.html", "Running tests", "Checking the page") and, once landed, what it was checked with and the preview link. Raw tool output never shows on a card. When a Space goes live the Stream gets one `● clock is live` line with the address.
- **A Space** shows its live address or stage in one line under the header, and a Blocked item when something truly waits for you.
- **Questions** dock above the composer as one amber line and never scroll away. Tab opens the options in the composer's place, `1` to `9` pick, `t` writes your own answer and your draft is kept.
- **Tool calls** fold into one meta row per turn. A failed call stays visible. `Ctrl+O` unfolds them.
- **Footer**: the chat model and what is left in its pool. No key hints.
- **Images**: a preview screenshot is drawn on the newest finished card with Kitty Unicode placeholders, so it scrolls and clears with the text. Older cards keep the caption and the link.

The empty Stream shows the Sovereign Basilica.

### Watching an agent

Tab to a card and press Enter, or say "show me the chime agent". The agent view is read only and has no composer. It leads with the outcome and the preview, then one line per tool call with its evidence under it. `o` opens the preview or live site, `u` undoes the change, `l` lands a ready one, `j` and `k` scroll, `G` follows the latest step. A helper agent is one `↳` line and Enter opens it. Esc returns to the chat at the same place.

---

## The Key Map

Every key goes through one map, configured in the `[keys]` section of `~/.config/pantheon/config.toml` and printed by `pantheon keys`. See [configuration](configuration.md#keys) for the format and the full default map. The keys to remember are Enter, Esc, Tab, `Ctrl+P`, `Ctrl+C` and `Ctrl+O`.

| Keys | What it does |
| --- | --- |
| `Enter` | Send, or open what is highlighted |
| `Esc` | Close one layer. It never quits and never stops a turn |
| `Tab`, `Shift+Tab` | Next or previous question or card |
| `Ctrl+P` | Go into a Space, an agent or a question. `Ctrl+P` then `Enter` jumps to the last other Space |
| `Ctrl+C` | Stop the current turn |
| `Ctrl+O` | Fold or unfold tool details |
| `Ctrl+S` | Stop the turn and send the draft now |
| `Ctrl+J`, `Shift+Enter` | New line |
| `Up`, `Down` | Previous and next prompt. `Up` on an empty draft first pulls back a queued message |
| `Right` | Accept ghost text |
| `PgUp`, `PgDn`, `Shift+Up`, `Shift+Down` | Scroll |
| `Ctrl+End` | Jump to the latest message |
| `Ctrl+D` | Quit with an empty draft |

Readline editing works in the composer and is not part of the map. There are no function keys and no Alt chords, so the defaults work with any keyboard layout.

---

## Slash Commands

Six commands remain. Everything else is said in plain words, for example "undo that", "make it live", "go to clock" or "stop using my files".

| Command | What it does |
| --- | --- |
| `/in [space or agent]` | Go into a Space or open an agent. With no argument it opens the picker |
| `/out` | Back to the Stream |
| `/model [model]` | Change the chat model for this pane only. With no argument it lists the models |
| `/quotas` | Show quotas |
| `/keys` | Show the key map |
| `/quit` | Leave Pantheon |

The Stream and each Space keep their own conversation. `/in` carries the last exchange of the place you left into your next message, so "continue with that" works.

### Side question

Type `?` as the first character of an empty draft to ask a quick question that never lands in the chat. `Ctrl+S` moves the answer into the chat. Esc discards it.

### Sending while a turn runs

`Enter` queues the draft and sends it when the turn ends. `Ctrl+S` stops the turn and sends now. `Ctrl+C` stops the turn.

---

## Local Access

Pantheon is remote first. Local access is ad hoc, per request, with no linked folders. Nothing is remembered.

- **"here"** means the folder this pane runs in, or a folder you name in the sentence.
- **On**: `@file`, a leading `!`, or the word "here" in a sentence switches it on for this pane. It stays on until you say "stop using my files" or the pane closes.
- **Four things you can say**: read here ("look at notes.md here"), put here ("save the clock screenshot here"), bring in ("use the files in ./designs for clock") and run here (`!go test ./...`).
- **Agents deliver here**. A request that says "here" records the pane and the path with the work. When the agent finishes, its file goes through the server to the pane. If the pane has closed, the card says `ready, say "put it here"`. Agents never touch your machine directly.
- **Marks while it is on**: a double rule above the composer, a cyan `⇄` before the prompt and `local read/write <path>` at the right of the composer row.
- **Guards**: destructive commands, writes outside the folder and credential paths are blocked with one red line that says why. No popups.
- **One undo**: every local write goes to a revert journal on disk, and "undo that" covers it.
- When the laptop is away the chat says "your laptop is not connected". Local access is off in SSH sessions.

---

## Terminal Support

- Synchronized output is always on. Terminals that do not know the mode ignore it.
- The mouse uses cell motion. Full motion tracking is only enabled when haptics are on and the session is local.
- `NO_COLOR` is honoured. A 16 colour terminal and a 256 colour terminal are supported, and truecolor is used only when the terminal says it supports it.
- The theme is explicit, so the terminal is never asked for its background colour and the workspace never waits for an answer.
- The Bubble Tea background probe is removed at build time with a Go overlay, so the workspace never waits five seconds for a terminal that does not answer the OSC 11 query. `go install` keeps the upstream Bubble Tea behaviour and `make build` applies the overlay.
- `TERM=dumb` or no terminal at all prints one line and exits. Use `pantheon in <space> -p "<prompt>"` for a one shot run.
- The boot splash shows the basilica while the TUI starts. Turn it off with `ui.boot_splash = false`.
- All times are shown in your local time zone.
- The smallest supported size is 40 by 10. Below that one row says that Pantheon needs 40 by 10.

---

## Speed

A sandbox claim from the warm pool takes roughly 0.3 to 0.9 seconds. A cold start of a worker image takes much longer. No surface promises a claim under 100 milliseconds.

---

## Ghost Text, Tab Titles and Haptics

- **Ghost text** completes the draft while you type, from the local Apple model on macOS 26 Apple Silicon or the server micro model elsewhere. `Right` accepts it. Turn it off with `ui.ghost_text = false`.
- **Tab titles** follow the topic of the conversation.
- **Screenshot guard**: pasted screenshots are read with local OCR and files are scanned for tokens before upload. A match becomes a docked question.
- **Haptics**: on macOS Apple Silicon the trackpad gives quiet feedback on clicks, scroll edges and alerts. Turn it off with `ui.haptics = false`.

`PANTHEON_INTELLIGENCE_PROVIDER` picks the provider (`auto`, `apple`, `remote` or `off`), and `pantheon doctor` shows which one is active.

## Clipboard, Links, File Drop, and Modern Terminal Protocols

- **Synchronized output**: every frame is wrapped in the synchronized output markers. Terminals that do not know the mode ignore them, so no allow list is needed.
- **OSC 9;4 native tab and taskbar progress**: drives your terminal's native progress bar during streaming, `!` commands, file uploads, and active runs, resetting cleanly on completion, cancel, and exit.
- **OSC 99 Kitty desktop notifications (with OSC 9 fallback)**: sends desktop alerts for background work while the terminal is not focused. Use Inspect to open the work. Decision actions are for explicit or legacy decisions.
- **Kitty graphics inline images (`[ui] inline_images = true`)**: renders crisp downscaled PNG thumbnails directly inside Stream turns and agent views on Rex, Ghostty, Kitty, and WezTerm, staying within an 8 MB decoded byte budget and clearing terminal image memory when an agent view opens or closes and on exit.
- **Zero-poll realtime pulse (`/api/v1/realtime`)**: maintains one persistent SSE subscription backed by PostgreSQL `LISTEN / NOTIFY` (with an automatic in-process broadcast fallback) so runs, step rail updates, work updates, and multi-device Stream events arrive in milliseconds without background polling.
- **Zero-install embedded SSH TUI and Git origin**: when `PANTHEON_SSH_ADDR` and OpenSSH public keys (`PANTHEON_SSH_AUTHORIZED_KEYS` or `PANTHEON_SSH_AUTHORIZED_KEYS_FILE`) are enabled on `pantheond` (or via Helm `ssh.enabled: true`), clients connect directly over SSH (`ssh -p 2222 user@host`) with strict public-key-only fail-closed auth and zero local CLI install. The same SSH endpoint also serves non-PTY Git operations (`git clone ssh://user@host:2222/<space>.git`).
- **Zero-drop BLAKE3 blobs**: artifacts, screenshots, and frozen checkpoints verify immutably via BLAKE3 digests (`/api/v1/blobs`).
- **OSC 52 clipboard (`Ctrl+T`)**: copies the latest assistant reply directly to your local clipboard even across SSH or tmux sessions.
- **OSC 8 hyperlinks**: live `/preview/` URLs and artifact download links render as clickable links in supporting terminals.
- **Drag-and-drop file upload**: dropping a file path into the composer uploads it via `/api/v1/artifacts` and attaches it to the next turn.
- **OSC 7501 program status protocol**: automatically emits `idle`, `working`, `done`, `blocked`, and `error` status sequences so terminals such as Rex, Ghostty, and iTerm show live tab indicators and jump directly to waiting Pantheon sessions. Override detection with `PANTHEON_PROGRAM_STATUS=1` or `0`.

## External MCP Provider (`pantheon mcp`)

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
