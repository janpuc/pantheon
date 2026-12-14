#!/usr/bin/env bash
set -euo pipefail

HOME_DIR="${HOME:-/home/pantheon}"
mkdir -p "$HOME_DIR/.local/bin" "$HOME_DIR/.config" "$HOME_DIR/.pi/agent"

show_status() {
  echo "Pantheon Subscription CLI Runner Status (HOME=$HOME_DIR)"
  echo "--------------------------------------------------------"
  for cli in pi claude codex agy; do
    if command -v "$cli" >/dev/null 2>&1; then
      bin=$(command -v "$cli")
      echo "  [installed] $cli -> $bin"
    else
      echo "  [missing]   $cli"
    fi
  done
  echo ""
  echo "Run one of:"
  echo "  pantheon-login pi      # Official Pi interactive login"
  echo "  pantheon-login claude  # Official Claude Code login"
  echo "  pantheon-login codex   # Official OpenAI Codex login"
  echo "  pantheon-login agy     # Official Antigravity CLI login"
}

target="${1:-status}"
case "$target" in
  status|--help|-h)
    show_status
    ;;
  pi)
    exec pi
    ;;
  claude)
    exec claude auth login
    ;;
  codex)
    exec codex login --device-auth
    ;;
  agy)
    if command -v agy >/dev/null 2>&1; then
      exec agy login --no-browser
    else
      echo "agy binary is not installed in $HOME_DIR/.local/bin/agy yet."
      echo "Copy the official Linux binary into the persistent PVC path $HOME_DIR/.local/bin/agy and re-run: pantheon-login agy"
      exit 1
    fi
    ;;
  *)
    echo "Unknown CLI: $target"
    show_status
    exit 1
    ;;
esac
