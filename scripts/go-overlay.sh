#!/usr/bin/env bash
# Prepares a Go build that drops the Bubble Tea background colour probe and
# prints the path of the overlay JSON.
#
# Bubble Tea v1 calls lipgloss.HasDarkBackground() in its package init. That
# sends an OSC 11 query and waits up to five seconds when the terminal never
# answers. Pantheon always sets an explicit background kind and colour
# profile, so the probe only delays the start.
#
# The Go toolchain refuses to replace files that live under the module cache,
# so the pinned Bubble Tea module is exposed through a Go workspace that points
# at the very same files. The overlay then swaps the probe file for the empty
# stand-in in build/overlay. The module cache stays untouched and no replace
# directive is needed, so go install keeps the upstream behaviour.
#
# Usage:
#   GOWORK=bin/overlay/go.work go build -overlay="$(./scripts/go-overlay.sh)" ./cmd/pantheon
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${repo_root}"
unset GOWORK

work_dir="${repo_root}/bin/overlay"
stub="${repo_root}/build/overlay/bubbletea_tea_init.go"
mkdir -p "${work_dir}"

if [ ! -f "${stub}" ]; then
  echo "go-overlay: missing overlay stub ${stub}" >&2
  exit 1
fi

go mod download github.com/charmbracelet/bubbletea
module_dir="$(go list -m -f '{{.Dir}}' github.com/charmbracelet/bubbletea)"
if [ ! -d "${module_dir}" ]; then
  echo "go-overlay: Bubble Tea is not in the module cache after go mod download" >&2
  exit 1
fi

link="${work_dir}/bubbletea"
rm -rf "${link}"
ln -s "${module_dir}" "${link}"

go_version="$(awk '/^go /{print $2; exit}' go.mod)"
cat > "${work_dir}/go.work" <<EOF
go ${go_version}

use (
	${repo_root}
	${link}
)
EOF

export GOWORK="${work_dir}/go.work"
workspace_module_dir="$(go list -m -f '{{.Dir}}' github.com/charmbracelet/bubbletea)"

overlay_json="${work_dir}/bubbletea.json"
cat > "${overlay_json}" <<EOF
{"Replace":{"${workspace_module_dir}/tea_init.go":"${stub}"}}
EOF

printf '%s\n' "${overlay_json}"
