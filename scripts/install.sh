#!/usr/bin/env bash
set -euo pipefail

REPO="${PANTHEON_REPO:-janpuc/pantheon}"
INSTALL_DIR="${PANTHEON_INSTALL_DIR:-${HOME}/.local/bin}"
VERSION="${PANTHEON_VERSION:-latest}"

uname_s="$(uname -s | tr '[:upper:]' '[:lower:]')"
uname_m="$(uname -m)"

case "${uname_s}" in
  linux|darwin) OS="${uname_s}" ;;
  *) echo "Unsupported OS: ${uname_s}" >&2; exit 1 ;;
esac

case "${uname_m}" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *) echo "Unsupported architecture: ${uname_m}" >&2; exit 1 ;;
esac

if [[ "${OS}" == "darwin" && "${ARCH}" != "arm64" ]]; then
  echo "macOS release binaries are published for darwin/arm64. Build from source for Intel Macs." >&2
  exit 1
fi

if [[ "${VERSION}" == "latest" ]]; then
  VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1)"
  if [[ -z "${VERSION}" ]]; then
    echo "Failed to resolve latest release tag from ${REPO}" >&2
    exit 1
  fi
fi

ASSET="pantheon_${VERSION}_${OS}_${ARCH}"
BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

echo "Downloading ${ASSET} from ${REPO} (${VERSION})"
curl -fsSL "${BASE_URL}/${ASSET}" -o "${TMP_DIR}/${ASSET}"
curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMP_DIR}/checksums.txt"

EXPECTED="$(awk -v f="${ASSET}" '$2 == f {print $1}' "${TMP_DIR}/checksums.txt")"
if [[ -z "${EXPECTED}" ]]; then
  echo "Checksum entry not found for ${ASSET}" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
else
  ACTUAL="$(shasum -a 256 "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
fi

if [[ "${EXPECTED}" != "${ACTUAL}" ]]; then
  echo "Checksum mismatch for ${ASSET}: expected ${EXPECTED}, got ${ACTUAL}" >&2
  exit 1
fi

mkdir -p "${INSTALL_DIR}"
install -m 0755 "${TMP_DIR}/${ASSET}" "${INSTALL_DIR}/pantheon"
echo "Installed pantheon ${VERSION} to ${INSTALL_DIR}/pantheon (SHA-256 verified)."
echo "Run 'pantheon init' to configure ~/.config/pantheon/config.toml."
