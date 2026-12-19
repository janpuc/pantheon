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
| `pantheon init` | Run the interactive first-run setup wizard (`~/.config/pantheon/config.toml`) |
| `pantheon config [show\|set\|use\|path]` | View masked config, update settings or keybindings, or switch profiles |
| `pantheon doctor` | Run end-to-end diagnostics against config, server, quotas, push, intelligence, and terminal |
| `pantheon completion <shell>` | Print a bash, zsh or fish completion script |
| `pantheon profile <show\|use\|list>` | List and switch named server profiles |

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

Running `pantheon` (or `pantheon in <space>`) opens the full-screen terminal workspace. The theme is explicit, so the terminal is never asked for its background colour. The boot splash is off by default.

### The Chrome

There are three pieces of chrome, and each is generated from the same tables the handlers use.

- **Header row**: the brand glyph and the name of the mounted Space, or `Stream` when none is mounted. On the right it counts only the work that is off screen, `○ 1 working` and `◆ 2 waiting`. When all waiting work sits in one other Space it says `◆ 1 in garden`. A click on the name opens the Space picker. Zero counts are not drawn.
- **Composer**: one rule above it carries the live activity, such as `Streaming`, `Running command` or `? side question`, with one timer while something runs.
- **Footer**: one quiet line. It shows the chat model and the pool it draws on with what is left. It lists a key only when that key acts right now and is not already named elsewhere on screen. Each key hint shows once per screen.

The empty Stream shows the Sovereign Basilica with one line of keys. A Space with history never shows it.

### One Pane

There are no screens to switch. `/in <space>` mounts a Space and `/out` goes back. `Enter` on a work card opens the read only view of its agent. `Esc` goes back one level and never quits.

### Who is speaking

No label names a speaker. Your turns have a cyan bar on every line. The reply is plain text. A note from Pantheon is muted with a `·`. Work is a card. A question has an amber `◆`.

### Tool calls

A finished turn folds its tool calls into one meta row, for example `6.2s  412 tok  3 tools, 1 failed ▸`. A failed call stays visible under a folded turn, one line with the tool, what it was given and how long it took, then one `↳` line with the reason. Up to three failed calls are drawn, and `+N more failed` counts the rest. `Ctrl+O` unfolds every call in the same one line plus one result line form.

### Work cards

Each piece of work is one card, placed where it was asked for and updated in place. It shows three things without being opened.

- **What was asked**: the title, with the change number and its state on the right, such as `clock #1 · working 1:12` or `clock #1 · landed 11:05`.
- **What happens now**: the current step in plain words with the model on the right. A quiet agent reads `no update for 48s`, never `stuck`.
- **Whether anything is wrong**: a failed check stays visible as a `×` line, and a landed card shows what it was checked with, such as `5 files +505 · tests ✓ · page ✓ · 2m05s`, and the preview link.

Landed, the preview works and live are three separate facts. `page ✓` means a real browser opened the advertised address and found the expected content.

Focus the items with `Tab`. `Enter` on a card opens its agent. A landed card offers `u` to undo it, and a ready card offers `D` to land it.

### Watching an agent

`Enter` on a card or `/in <agent>` opens the transcript of that agent. It is read only and has no composer, because words in the Stream already reach the work. Tool calls are one line each, with evidence such as the link and the screenshot right under the line it belongs to. A helper agent is one `↳` line and `Enter` opens it. `Esc` goes back to the same place. Scrolling up pauses following and `End` resumes it.

---

## The Key Map

One key table drives the handlers, the hint rows and the Shortcuts overlay, so help cannot drift from behaviour. The tables below are that table, split by surface. Rows marked as fixed cannot be remapped.

### Everywhere

| Keys | Action | What it does |
| --- | --- | --- |
| `Ctrl+P` | `palette` | Open the Picker |
| `Ctrl+L` | `models` | Pick the chat model |
| `Alt+U` or `Ctrl+G` | `usage` | Show quotas |
| `Ctrl+/` | `help` | Show these keyboard shortcuts |
| `Alt+/` | `side_peek` | Ask a side question |
| `Ctrl+O` | `toggle_tools` | Fold or unfold the blocks |
| `Esc` | `close` | Go back one level |
| `Ctrl+C` | `interrupt` | Stop the turn, then the app |
| `Ctrl+D` | `quit` | Quit with an empty composer |

### Stream, composer

| Keys | Action | What it does |
| --- | --- | --- |
| `Enter` | `send` | Send the message or queue it |
| `Alt+Enter` or `Ctrl+Enter` | `send_now` | Interrupt and send now |
| `Shift+Enter` or `Ctrl+J` | `newline` | Insert a new line |
| `Alt+Up` or `Ctrl+N` | `queue_edit` | Pull the queued message back |
| `Up`, `Down` | `history` | Previous and next prompt |
| `Right` | `complete` | Accept the suggestion |
| `?` | `peek_char` | Side question on an empty draft |
| `!` | `shell_char` | Local shell on an empty draft |
| `Ctrl+A`, `Ctrl+E`, `Ctrl+K`, `Ctrl+U`, `Ctrl+W`, `Ctrl+Y` | `line_edit` | Readline editing |
| `Alt+B`, `Alt+F`, `Alt+Left`, `Alt+Right`, `Ctrl+Left`, `Ctrl+Right` | `word_jump` | Jump by word |

The composer is a text field, so readline wins every conflict inside it. `Ctrl+K` and `Ctrl+U` kill text, they never open an overlay.

### Stream, transcript

| Keys | Action | What it does |
| --- | --- | --- |
| `PgUp`, `PgDn` | `scroll_page` | Scroll the transcript |
| `Ctrl+Home` | `scroll_top` | Jump to the start |
| `Ctrl+End` | `scroll_bottom` | Jump to the latest output |
| `Tab` or `Alt+K` | `focus_blocks` | Move to the items |
| `Alt+Y` or `Ctrl+T` | `copy_reply` | Copy the latest reply |
| `Alt+Z` or `Ctrl+X` | `undo` | Undo the last turn |
| `Alt+R` or `Ctrl+R` | `retry` | Undo and resend the last turn |

### Stream, transcript blocks

| Keys | Action | What it does |
| --- | --- | --- |
| `j`, `k`, `Up`, `Down` | `block_move` | Move between blocks |
| `y` | `block_copy` | Copy the focused block |
| `Enter` | `block_fold` | Open the focused item |
| `o` | `block_open` | Watch the agent of this work |
| `u` | `block_undo` | Undo the delivered change |
| `D` | `block_deliver` | Deliver the ready change |
| `Esc`, `Tab`, `i` | `block_back` | Return to the composer |

### Side question

| Keys | Action | What it does |
| --- | --- | --- |
| `Alt+P` or `Ctrl+F` | `peek_promote` | Promote into Stream |
| `Alt+S` or `Ctrl+S` | `peek_save` | Save to the Brain |
| `Esc` | `peek_discard` | Discard the side question |

### Overlays

| Keys | Action | What it does |
| --- | --- | --- |
| `Esc` | `overlay_close` | Close the overlay |
| `Up`, `Down`, `PgUp`, `PgDn` | `overlay_move` | Move or scroll |
| `Tab` | `overlay_tab` | Next tab or scope |
| `Enter` | `overlay_select` | Select the highlighted row |
| `r` | `overlay_refresh` | Refresh the quotas |

### Notes on the Keys

- A key keeps one intent per surface. A capital guards the action that moves `main`: `D` lands a ready card.
- There are no function keys.
- Nothing asks for a confirmation. Landed work offers `u` on its card, and landing offers `u` to undo for 8 seconds.
- `Esc` goes back one level and never quits or stops a turn. `Ctrl+C` interrupts.
- `Enter` while a turn runs queues the message. `Alt+Enter` or `Ctrl+Enter` interrupts the turn and sends now.
- On macOS the Option key sends Alt. The actions that list a second key work without holding Option: the quotas view (`Ctrl+G`), send now (`Ctrl+Enter`), the word jumps (`Ctrl+Left` and `Ctrl+Right`) and the items (`Tab`).

---

## Slash Commands

Six commands remain. Everything else is said in plain words and the chat acts on it, for example "undo that", "make it live", "steer the clock build to use a map" or "stop using my files".

| Command | What it does |
| --- | --- |
| `/in [space or agent]` | Mount a Space or open an agent. With no argument it opens the Picker on Spaces. Coming in shows where you left off |
| `/out` | Back to the global Stream, or out of an agent. Shows only inside a Space or an agent |
| `/model [model]` | Change the chat model for this pane only. With no argument it opens the Picker on models |
| `/quotas` | Show quotas. Also `/usage` |
| `/keys` | Keyboard shortcuts and settings. Also `/help` |
| `/quit` | Leave Pantheon. Also `/exit` |

The global Stream and each Space keep their own conversation. Two panes in one Space share it. `/in` carries the last exchange of the place you left into the next message of this pane only, so "continue with that" works.

---

## Overlays

### The Picker

`Ctrl+P` opens the Picker. It lists Spaces recent first, then the chat models with their tier and pool, then actions. `Tab` cycles the scope between All, Spaces, Models and Actions. `Enter` selects.

### Quotas

`Alt+U` or `Ctrl+G` opens the quotas view. It has three tabs: **Quotas**, **Routing** and **Scoreboard**.

- **Quotas** lists every pool with its windows, the share left in each window, the reset time in your local time zone, the roles that draw from the pool and the burn rate. `r` refreshes.
- **Routing** lists the effective policy of every role and marks a live override, with the configured value next to it.
- **Scoreboard** lists the measured performance of every model on your own workload.

### Shortcuts and Settings

`Ctrl+/` or `/keys` opens the Shortcuts overlay. It has two tabs, **Keys** and **Settings**.

- **Keys** starts with the keys that act on the current screen, then the keys of that screen by surface. Type to filter, and a filter searches every key. `Ctrl+R` remaps the highlighted action, and `Backspace` restores the default.
- **Settings** holds the toggles for ghost text suggestions, the next step chip, command risk checks, command triage, the terminal tab title, screenshot text recognition, the local intelligence provider, Force Touch haptics, inline images, the boot splash and the idle screen. Every change is written to `~/.config/pantheon/config.toml`.

### Side question

A side question is a quick question that never pollutes the Stream. Open it with `Alt+/` or by typing `?` as the first character of an empty composer. It is scoped to the mounted Space.

- `Alt+P` promotes the exchange into the Stream.
- `Alt+S` saves the answer to the Brain.
- `Esc` discards it with no trace in the Stream.

---

## Sending While a Turn Runs

- `Enter` while chat is working queues the message. The queued text shows above the composer and is sent when the turn ends.
- `Alt+Up` pulls the queued message back into the composer.
- `Alt+Enter` or `Ctrl+Enter` interrupts the running turn and sends the text now.
- `Ctrl+C` interrupts the turn. `Esc` goes back one level and does not stop it.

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
- The mouse uses cell motion. Full motion tracking is only enabled when Force Touch haptics are on and the session is local.
- `NO_COLOR` is honoured. A 16 colour terminal and a 256 colour terminal are supported, and truecolor is used only when the terminal says it supports it.
- The theme is explicit, so the terminal is never asked for its background colour and the workspace never waits for an answer.
- The Bubble Tea background probe is removed at build time with a Go overlay, so the workspace never waits five seconds for a terminal that does not answer the OSC 11 query. `go install` keeps the upstream Bubble Tea behaviour and `make build` applies the overlay.
- `TERM=dumb` or no terminal at all prints one line and exits. Use `pantheon in <space> -p "<prompt>"` for a one shot run.
- The boot splash is off by default. Turn it on with `ui.boot_splash` in `~/.config/pantheon/config.toml`.
- All times are shown in your local time zone.
- The smallest supported size is 40 by 10. Below that one row says that Pantheon needs 40 by 10.

---

## Speed

A sandbox claim from the warm pool takes roughly 0.3 to 0.9 seconds. A cold start of a worker image takes much longer. No surface promises a claim under 100 milliseconds.

---

## Local Intelligence Layer (Apple Neural Engine and Remote Parity)

Pantheon includes a unified client-side Local Intelligence Layer designed purely for terminal UX speed, safety, and polish (never replacing frontier models for coding, build briefs, Brain distillation, or RLM `llm.map`):

- **macOS Apple Silicon (`darwin/arm64`)**: compiles a small in-process Swift static library directly into the `pantheon` CLI binary with weak-linked `FoundationModels.framework` (Apple Neural Engine on macOS 26+) and `Vision.framework` (macOS 15+ OCR). Zero extra daemons, zero local ports, and safe launch on older macOS versions.
- **Linux, Intel macOS, and Remote Parity**: routes the exact same capabilities transparently to your server `roles.microTask` model via `POST /api/v1/stream/suggest` (`mode: "next_step"`), `POST /api/v1/micro/classify-cmd`, `POST /api/v1/micro/triage-output`, and `POST /api/v1/micro/tab-title`, with optional local `tesseract` OCR on Linux.

Five micro-features work automatically in Stream:

1. **Streaming ghost autocomplete and empty-composer next-step chips**: streams inline completions at the cursor (`60ms` debounce on Apple Neural Engine, `300ms` on remote, instant cancel on next keystroke), warms local KV cache right after each reply, and offers a 2 to 5 word follow-up chip on an empty composer. Press `Tab` for the next word, or `Right Arrow` for the full suggestion, and `Esc` to dismiss.
2. **Command safety risk badges (`read-only`, `mutating`, `destructive`)**: instant deterministic classification with concise glosses on both `[Run (y) / Deny (n)]` `local.exec` approval bars and a quiet line directly under the `!` shell mode.
3. **Failed `!` command one line triage**: non-zero `!` commands surface a concise root-cause hint directly on the collapsed command header alongside `exit N`.
4. **Live semantic terminal tab titles**: updates OSC 0 terminal tab titles (`Pantheon / Fix SQLite Lock` or `Pantheon (2) / Fix SQLite Lock`) without middle dots, dashes, or quotes.
5. **Pre-upload screenshot OCR and secret guard**: runs local OCR on pasted or attached screenshots (`Vision.framework` on macOS, optional `tesseract` on Linux) and scans both OCR text and text, config and code files for tokens or private keys before uploading. Any match pauses with an amber `[Attach anyway (y) / Drop (n)]` bar. Clean screenshot text feeds bounded context into autocomplete.

Configure `[intelligence]` in `~/.config/pantheon/config.toml`, override with `PANTHEON_INTELLIGENCE_PROVIDER`, inspect status in `pantheon doctor`, or toggle every switch in the Settings tab of the Shortcuts overlay.

## Force Touch Haptics

On macOS Apple Silicon (`darwin/arm64`), Pantheon provides native in-process Force Touch tactile feedback across hover targets, clicks, wheel scroll cadence, scroll boundaries, scroll edges, and alerts. Every trigger loads calibrated defaults from `[haptics]` in `~/.config/pantheon/config.toml` (`off`, `light`, `medium`, or `strong` per event, plus step cadence and millisecond cooldowns) and stays completely silent on unsupported platforms.

Turn haptics on and off from the Settings tab of the Shortcuts overlay. The per-event strengths live in `~/.config/pantheon/config.toml` under `[haptics]`.

## Clipboard, Links, File Drop, and Modern Terminal Protocols

- **Synchronized output**: every frame is wrapped in the synchronized output markers. Terminals that do not know the mode ignore them, so no allow list is needed.
- **OSC 9;4 native tab and taskbar progress**: drives your terminal's native progress bar during streaming, `!` commands, file uploads, and active runs, resetting cleanly on completion, cancel, and exit.
- **OSC 99 Kitty desktop notifications (with OSC 9 fallback)**: sends desktop alerts for background work while the terminal is not focused. Use Inspect to open the work. Decision actions are for explicit or legacy decisions.
- **Kitty graphics inline images (`[ui] inline_images = true`)**: renders crisp downscaled PNG thumbnails directly inside Stream turns and agent views on Rex, Ghostty, Kitty, and WezTerm, staying within an 8 MB decoded byte budget and clearing terminal image memory when an agent view opens or closes and on exit.
- **Zero-poll realtime pulse (`/api/v1/realtime`)**: maintains one persistent SSE subscription backed by PostgreSQL `LISTEN / NOTIFY` (with an automatic in-process broadcast fallback) so runs, step rail updates, work updates, and multi-device Stream events arrive in milliseconds without background polling.
- **Zero-install embedded SSH TUI and Git origin**: when `PANTHEON_SSH_ADDR` and OpenSSH public keys (`PANTHEON_SSH_AUTHORIZED_KEYS` or `PANTHEON_SSH_AUTHORIZED_KEYS_FILE`) are enabled on `pantheond` (or via Helm `ssh.enabled: true`), clients connect directly over SSH (`ssh -p 2222 user@host`) with strict public-key-only fail-closed auth and zero local CLI install. The same SSH endpoint also serves non-PTY Git operations (`git clone ssh://user@host:2222/<space>.git`).
- **Zero-drop BLAKE3 blobs**: artifacts, screenshots, and frozen checkpoints verify immutably via BLAKE3 digests (`/api/v1/blobs`).
- **OSC 52 clipboard (`/copy` and `Alt+Y`)**: copies the latest assistant reply directly to your local clipboard even across SSH or tmux sessions.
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
