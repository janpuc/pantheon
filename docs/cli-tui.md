# CLI and Terminal TUI

The `pantheon` CLI is a single static Go binary built for `darwin/arm64`, `darwin/amd64`, `linux/arm64`, and `linux/amd64`. It serves two roles cleanly: an interactive Stream workspace and an OpenAPI 3.1 operation-driven command-line client.

Mount a Space with `/in <space>`. Ask questions and request file changes without leaving the Stream. Verified changes ship by default. Review mode is an explicit Space setting.

The Stream is the only surface. Work you ask for shows up in the conversation as a run card that you can expand for the diff, the checks and the steps, and undo with `u`. `/changes` opens the full change history over the Stream when you want it, and `Esc` closes it.

## Installation Channels

All five official install channels ship identical binaries with published SHA-256 checksums and GitHub SLSA v1 build provenance attestations:

### 1. Verified Shell Installer

```bash
curl -fsSL https://pantheon.is/install.sh | sh
```

Pin a specific release tag with `PANTHEON_VERSION`:

```bash
PANTHEON_VERSION=v1.36.2 curl -fsSL https://pantheon.is/install.sh | sh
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
  --version 1.36.2 --namespace ai --create-namespace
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
| `pantheon doctor` | Run end-to-end diagnostics against config, server, Restate, quotas, push, intelligence, and terminal |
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

# Inspect change history and resolve a legacy decision if one exists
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

The workspace uses three pieces of chrome, and every piece is generated from the same tables the handlers use.

- **Header row**: the brand glyph and `Stream`, or `Changes  Esc close` while the change history is open, then the live counters on the right (`» N running`, `◆ N needs you`, `◇ N ready`) and the mounted Space with its branch. A click on the Space opens the Space picker. Zero counters are not drawn.
- **Rail**: one full width rule above the composer. It carries the live activity on the left (`Streaming`, `Running command`, `Uploading files`, `? side question`, `! shell on this machine`), one animated beam and one timer while something runs, and the live annotation on the right (lines below, queued messages, or the low pool warning).
- **Status row**: one line at the bottom. On the left it shows the chat model, the pool it draws on with what is left and when it resets, and the context share of the last turn. On the right it shows the keys that act right now, so the row changes with the focused surface and the running state. It stays empty on the empty Stream, where the line under the basilica teaches the keys, and while an overlay is open, because the overlay names its own keys. Each key hint shows once per frame.

### One Pane

There are no surfaces to switch. Switch Spaces with `/in <space>` or the Space picker on the header. `/changes`, the `Change history` action of the Picker (`Ctrl+P`) or `o` on a run card open the change history over the Stream. `Esc` closes it.

### Tool calls

A finished turn folds its tool calls into one meta row, for example `deepseek-v4.1-flash  6.2s  412 tok  3 tools, 1 failed ▸`. A failed call stays visible under a folded turn, one line with the tool, what it was given and how long it took, then one `↳` line with the reason. Up to three failed calls are drawn, and `+N more failed` counts the rest. `Ctrl+O` unfolds every call in the same one line plus one result line form. Code Mode calls keep a short preview of their code.

### Run Cards

A run that chat starts for you renders in place in the conversation as one card.

- The first row is the title of the change, with its number on the right.
- The second row says what happens now in plain words, such as `Writing the change` or `Checking the change`, with a timer. When the run ends it says `Delivered #13, +117 -18, verified` or `Could not finish:` and one sentence.
- Each agent that joined the run, such as a parallel attempt or a CI repair, has an indented row with its model and whether it is working, done or failed.

Cards are folded. Focus the transcript blocks with `Tab`, move to a card and press `Enter` to unfold the checks, the diff and the steps inline. A delivered card offers `u` to undo it for as long as the change can be undone. In a Space in review mode a ready card offers `D` to deliver it. A click on a card folds or unfolds it, and a click on its action runs it.

---

## The Key Map

One key table drives the handlers, the hint rows and the Shortcuts overlay, so help cannot drift from behaviour. The tables below are that table, split by surface. Rows marked as fixed cannot be remapped.

### Everywhere

| Keys | Action | What it does |
| --- | --- | --- |
| `Ctrl+P` | `palette` | Open the Picker |
| `Ctrl+L` | `models` | Pick the chat model |
| `Alt+U` or `Ctrl+G` | `usage` | Show quotas |
| `F1` or `Ctrl+/` | `help` | Show these keyboard shortcuts |
| `Alt+/` | `side_peek` | Ask a side question |
| `Ctrl+O` | `toggle_tools` | Fold or unfold the blocks |
| `Esc` | `close` | Close the layer, then stop |
| `Ctrl+C` | `interrupt` | Stop the turn, then the app |
| `Ctrl+D` | `quit` | Quit with an empty composer |

### Stream, composer

| Keys | Action | What it does |
| --- | --- | --- |
| `Enter` | `send` | Send the message or queue it |
| `Alt+Enter` or `Ctrl+Enter` | `send_now` | Interrupt and send now |
| `Shift+Enter` or `Ctrl+J` | `newline` | Insert a new line |
| `Alt+Up` or `F4` | `queue_edit` | Pull the queued message back |
| `Up`, `Down` | `history` | Previous and next prompt |
| `Tab` | `complete` | Accept the next word |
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
| `Tab` or `Alt+K` | `focus_blocks` | Focus the transcript blocks |
| `Alt+Y` or `F5` | `copy_reply` | Copy the latest reply |
| `Alt+Z` or `F6` | `undo` | Undo the last turn |
| `Alt+R` or `F7` | `retry` | Undo and resend the last turn |

### Stream, transcript blocks

| Keys | Action | What it does |
| --- | --- | --- |
| `j`, `k`, `Up`, `Down` | `block_move` | Move between blocks |
| `y` | `block_copy` | Copy the focused block |
| `Enter` | `block_fold` | Fold the focused block |
| `o` | `block_open` | Open the change in the history |
| `u` | `block_undo` | Undo the delivered change |
| `D` | `block_deliver` | Deliver the ready change |
| `Esc`, `Tab`, `i` | `block_back` | Return to the composer |

### Side question

| Keys | Action | What it does |
| --- | --- | --- |
| `Alt+P` or `F2` | `peek_promote` | Promote into Stream |
| `Alt+S` or `F3` | `peek_save` | Save to the Brain |
| `Esc` | `peek_discard` | Discard the side question |

### Change History

These keys act only while the change history is open. `Esc` closes it once nothing inside it is open.

| Keys | Action | What it does |
| --- | --- | --- |
| `j`, `k`, `Up`, `Down` | `forge_move` | Move in the focused pane |
| `g`, `Home` | `forge_top` | Jump to the top |
| `G`, `End` | `forge_bottom` | Jump to the bottom |
| `Enter`, `l`, `Right` | `forge_open` | Focus the inspector |
| `Esc`, `h`, `Left` | `forge_back` | Back to the change graph |
| `PgUp`, `PgDn` | `forge_page` | Scroll the inspector |
| `Tab` | `forge_toggle_graph` | Show or collapse the graph |
| `/` | `forge_filter` | Filter the change graph |
| `.` | `forge_show_abandoned` | Show or fold the old changes |
| `1` | `forge_tab_diff` | Show the Diff tab |
| `2` | `forge_tab_steps` | Show the Steps tab |
| `3` | `forge_tab_xray` | Show the X-Ray tab |
| `]` | `forge_next_section` | Next file, step or group |
| `[` | `forge_prev_section` | Previous file or group |
| `v` | `forge_diff_mode` | Switch the diff mode |
| `w` | `forge_wrap` | Wrap or clip long diff lines |
| `t` | `forge_expand` | Unfold the worker thinking |
| `i` | `forge_compose` | Ask about the change |
| `s` | `forge_steer` | Steer the change |
| `S` | `forge_steer_now` | Steer the change right now |
| `y` | `forge_approve` | Approve the decision |
| `n` | `forge_decline` | Decline the decision |
| `r` | `forge_retry` | Retry the change |
| `R` | `forge_retry_other` | Retry on another model |
| `L` | `forge_land` | Land the ready change |
| `u` | `forge_undo` | Undo your last action |
| `z` | `forge_freeze` | Freeze the change |
| `f` | `forge_fork` | Fork a sibling change |
| `e` | `forge_export` | Export the change |
| `c` | `forge_clone` | Copy the clone command |
| `A` | `forge_abandon` | Abandon the change |
| `X` | `forge_cancel` | Cancel the running change |
| `?` | `forge_help` | Show the keys for this screen |

### Overlays

| Keys | Action | What it does |
| --- | --- | --- |
| `Esc` | `overlay_close` | Close the overlay |
| `Up`, `Down`, `PgUp`, `PgDn` | `overlay_move` | Move or scroll |
| `Tab` | `overlay_tab` | Next tab or scope |
| `Enter` | `overlay_select` | Select the highlighted row |
| `r` | `overlay_refresh` | Refresh the quotas |

### Notes on the Keys

- A key keeps one intent per surface. A capital guards the action that moves `main` or ends work: `D` delivers a ready card, `L` lands, `A` abandons, `X` cancels.
- Nothing asks for a confirmation. Delivered work offers `u` on its card. In the change history, landing and abandoning offer `u` to undo for 8 seconds, and cancelling offers `r` to retry the change.
- `Esc` closes the innermost layer first and only then interrupts the running turn.
- `Enter` while a turn runs queues the message. `Alt+Enter` or `Ctrl+Enter` interrupts the turn and sends now.
- On macOS the Option key sends Alt. The actions that list a second key work without holding Option: the quotas view (`Ctrl+G`), send now (`Ctrl+Enter`), the word jumps (`Ctrl+Left` and `Ctrl+Right`) and the transcript blocks (`Tab`).

---

## Slash Commands

The slash menu is grouped. It lists 19 commands in five groups: Space, Model, Stream, Changes and App.

| Group | Command | What it does |
| --- | --- | --- |
| Space | `/in <space>` | Mount or create a Space. With no argument it opens the Picker on Spaces |
| Space | `/out` | Back to the global Stream |
| Space | `/local [path\|off]` | Let chat and the `!` shell use files on this machine |
| Space | `/revert [path]` | Restore a local file from before chat edited it |
| Model | `/model <model>` | Change the chat model. With no argument it opens the Picker on models |
| Model | `/deep <prompt>` | One Frontier answer for this prompt |
| Model | `/compare <a> <b> <prompt>` | Answer with two models side by side |
| Stream | `/attach <path>` | Attach a local file to the next message |
| Stream | `/copy` | Copy the latest reply as clean text |
| Stream | `/retry` | Undo and resend the last turn |
| Stream | `/undo` | Undo the last turn back into the composer |
| Stream | `/clear` | Clear the visible transcript, history is kept |
| Changes | `/changes` | Open the change history over the Stream. `Esc` closes it |
| Changes | `/build <brief>` | Start work in the mounted Space |
| Changes | `/steer <note>` | Steer the running change at its next step |
| Changes | `/cancel [id]` | Cancel the running change |
| App | `/quotas` | Show quotas. Also `/usage` |
| App | `/keys` | Keyboard shortcuts and settings. Also `/help`, `/shortcuts`, `/settings` |
| App | `/quit` | Leave Pantheon. Also `/exit` |

`/out`, `/revert`, `/steer` and `/cancel` show up only when they apply.

---

## The Change History

`/changes` opens the history of every change over the Stream. It is where the advanced actions live: fork, freeze, export, restore and abandon. Every change is a node in a graph of one Space. A change is in one of these states:

| State | Badge | What it means |
| --- | --- | --- |
| running | `» RUNNING` | A build is working on it right now |
| needs you | `◆ NEEDS YOU` | An explicit or legacy decision waits for you |
| ready | `◇ READY` | Verified and waiting for manual Land, or an undone landing |
| landed | `○ LANDED` | The change is on the Space main branch |
| frozen | `❄ FROZEN` | The change is parked at a checkpoint |
| abandoned | `⊘ ABANDONED` | The change was abandoned |
| failed | `✕ FAILED` | The change failed and can be retried |

The graph is ordered by what it asks of you. Changes that need you come first, then running work, then landed history. Abandoned and failed changes are folded at the end and `.` shows them.

### Actions by State

The last row of the change history shows the keys that act on the selected change.

| State | Keys |
| --- | --- |
| running | `s` steer at next step, `S` steer now, `z` freeze, `f` fork, `X` cancel |
| needs you | `y` approve, `r` retry, `n` decline, `f` fork, `A` abandon |
| ready | `L` land, `f` fork, `z` freeze, `e` export, `A` abandon |
| landed | `u` undo, `f` fork, `e` export, `c` clone |
| frozen | `z` resume, `f` fork, `e` export, `A` abandon |
| failed, abandoned or declined | `r` retry, `R` retry on another model, `f` fork |

### Decisions

Routine builds do not ask for decisions. Failed verification leaves a failed draft. Frontier escalation follows the configured models. Use the existing keys when inspecting an explicit or legacy decision:

- `y` approves the decision. The run it names starts.
- `r` retries the change on the configured workhorse models.
- `n` declines the decision and keeps the change parked.

A change must be ready before it can land. Verified builds normally land automatically. In review mode, use `L` on a ready change.

### Land, Undo and Abandon

- **Land (`L`)** puts a ready change on the Space main branch when manual delivery is needed. Use **Undo (`u`)** on a landed change. Undo pushes a revert on a mirrored Space and resets local-only main when the landing is still at the tip.
- **Abandon (`A`)** gives up on a change. The notice offers `u` to restore it for 8 seconds.
- **Cancel (`X`)** stops a running change. The notice offers `r` to retry it. The change itself is abandoned, so `r` starts a fresh run from it.

### The Three Tabs

- **Diff** shows the change as a diff. `v` switches between the unified diff and the structural side by side view, `w` wraps or clips long lines, and `[` and `]` jump between files.
- **Steps** shows the live step rail of the change. `t` unfolds or folds worker thinking.
- **X-Ray** shows the telemetry events of the change, one row per event. All times are shown in your local time zone.

---

## Overlays

### The Picker

`Ctrl+P` opens the Picker. It lists Spaces recent first, then the chat models with their tier and pool, then actions. `Tab` cycles the scope between All, Spaces, Models and Actions. `Enter` selects.

### The Quotas Cockpit

`Alt+U` or `Ctrl+G` opens the quotas view. It has three tabs: **Quotas**, **Routing** and **Scoreboard**.

- **Quotas** lists every pool with its windows, the share left in each window, the reset time in your local time zone, the roles that draw from the pool and the burn rate. `r` refreshes.
- **Routing** lists the effective policy of every role and marks a live override, with the configured value next to it.
- **Scoreboard** lists the measured performance of every model on your own workload.

### Shortcuts and Settings

`F1` or `Ctrl+/` opens the Shortcuts overlay. It has two tabs, **Keys** and **Settings**.

- **Keys** starts with the keys that act on the current screen, then the keys of that screen by surface. The change history keys show only while the change history is open. Type to filter, and a filter searches every key. `Ctrl+R` remaps the highlighted action, and `Backspace` restores the default.
- **Settings** holds the toggles for ghost text suggestions, the next step chip, command risk checks, command triage, the terminal tab title, screenshot text recognition, the local intelligence provider, Force Touch haptics, inline images, the boot splash and the idle screen. Every change is written to `~/.config/pantheon/config.toml`.

### Side question

A side question is a quick question that never pollutes the Stream. Open it with `Alt+/` or by typing `?` as the first character of an empty composer. In the Stream it is scoped to the mounted Space, in the change history it is scoped to the selected change.

- `Alt+P` promotes the exchange into the Stream.
- `Alt+S` saves the answer to the Brain.
- `Esc` discards it with no trace in the Stream.

---

## Sending While a Turn Runs

- `Enter` while chat is working queues the message. The queued text shows above the composer and is sent when the turn ends.
- `Alt+Up` pulls the queued message back into the composer.
- `Alt+Enter` or `Ctrl+Enter` interrupts the running turn and sends the text now.
- `Esc` closes the innermost layer first. When nothing is open it interrupts the turn.

---

## Local Access

Pantheon is remote first. Local access is opt in.

- `/local` with no argument enables the current directory. `/local <path>` enables another directory. `/local off` revokes it for the session.
- While local access is on, `!` as the first character of an empty composer runs a shell command on this machine. Without `/local` the composer refuses it and says so.
- `local.exec` commands outside the allowlist pause on an inline confirmation bar.
- `/revert [path]` restores a local file from before chat edited it.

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
- **OSC 99 Kitty desktop notifications (with OSC 9 fallback)**: sends desktop alerts for background work while the terminal is not focused. Use Inspect to open change history. Decision actions are for explicit or legacy decisions.
- **Kitty graphics inline images (`[ui] inline_images = true`)**: renders crisp downscaled PNG thumbnails directly inside Stream turns and the change history on Ghostty, Kitty, and WezTerm, automatically clearing terminal image memory on `/clear`, when the change history opens or closes, and on exit.
- **Zero-poll realtime pulse (`/api/v1/realtime`)**: maintains one persistent SSE subscription backed by PostgreSQL `LISTEN / NOTIFY` (with an automatic in-process broadcast fallback) so runs, step rail updates, change history updates, and multi-device Stream events arrive in milliseconds without background polling.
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
