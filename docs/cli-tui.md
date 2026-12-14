# CLI and Terminal Interface

The `pantheon` static binary pairs a restrained 9-command CLI with a Pi-inspired Bubble Tea terminal workspace.

## Install

```bash
# Verified one-line installer (macOS and Linux, arm64 and amd64)
curl -fsSL https://pantheon.is/install.sh | sh

# mise
mise use -g github:janpuc/pantheon

# Homebrew
brew tap janpuc/pantheon https://github.com/janpuc/pantheon
brew install pantheon
```

## First-Class Commands

| Command | Purpose |
| --- | --- |
| `pantheon` | Open the interactive TUI connected to your control plane |
| `pantheon in <project> [-p "<prompt>"]` | Mount a project in TUI or run a single prompt non-interactively |
| `pantheon spark [--build] "<idea>"` | Capture a Spark from the terminal and optionally start a worker build |
| `pantheon push [--project p] <file>` | Upload a local file as a tracked artifact |
| `pantheon pull <id> [dest]` | Download an artifact bundle or file to local disk |
| `pantheon api [resource action]` | OpenAPI 3.1 operation-driven client for every server endpoint |
| `pantheon init` | Interactive `~/.config/pantheon/config.toml` setup |
| `pantheon config <subcommand>` | Manage settings, profiles, keybindings, and shell completions |
| `pantheon doctor` | Verify local config, server health, auth, quotas, push, and terminal setup |

## Terminal Interface Highlights

- **Three Calm Views**: Switch between Stream (`Alt+1`), Inbox (`Alt+2`), and Projects and Brain (`Alt+3`), or click tabs and utility triggers directly with your mouse.
- **Ghost-Text Autocomplete**: Tier-0 0ms local history and `/in <project>` matching paired with Tier-1 180ms server suggestions via `roles.microTask`. Press `Tab` to accept the next word, `Right Arrow` or `Shift+Tab` to accept the full suggestion, or `Esc` to dismiss.
- **Stream Undo and Retry**: Press `Alt+Z` (or `/undo`) to restore the last prompt into the composer, or `Alt+R` (or `/retry`) to undo and resend immediately.
- **Live Keybinding Remapping**: Press `Ctrl+/` (or `?` on Inbox and Projects) to open the Keyboard Shortcuts overlay. Remap any binding live via `/bind <action> <key>` or reset via `/bind reset`.
- **Transparent Terminal Theme**: Renders with zero hardcoded background fills so Catppuccin, Ghostty, Rex, and transparent terminal palettes stay crisp.
- **OSC 7501 Program Status**: Emits native terminal state (`idle`, `working`, `done`, `blocked`, `error`) and OSC 9 progress bars for tab badges and next-waiting-agent jumps.
- **Drag-and-Drop Uploads**: Drop or paste local file paths directly into the composer to upload and attach them to your next turn.

## Operation-Driven API Client (`pantheon api`)

`pantheon api` caches `/api/v1/openapi.json` locally for 10 minutes (`--refresh` forces a sync) and exposes every server route with positional path arguments and typed flags:

```bash
pantheon api
pantheon api runs steer --help
pantheon api runs steer <run-id> --message "Keep the patch minimal"
pantheon api inbox ship <card-id> --draft --dry-run
pantheon api stream suggest --project-id todo-demo --prefix "add unit tests for "
```
