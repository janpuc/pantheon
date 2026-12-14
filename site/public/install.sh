#!/bin/sh
set -eu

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

if [ "${VERSION}" = "latest" ]; then
  VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1)"
  if [ -z "${VERSION}" ]; then
    echo "Failed to resolve latest release tag from ${REPO}" >&2
    exit 1
  fi
fi

ARCHIVE="pantheon_${VERSION}_${OS}_${ARCH}.tar.gz"
RAW_BIN="pantheon_${VERSION}_${OS}_${ARCH}"
BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMP_DIR}/checksums.txt"

verify_sha() {
  file_path="$1"
  asset_name="$2"
  expected="$(awk -v f="${asset_name}" '$2 == f {print $1}' "${TMP_DIR}/checksums.txt")"
  if [ -z "${expected}" ]; then
    echo "Checksum entry not found for ${asset_name}" >&2
    exit 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "${file_path}" | awk '{print $1}')"
  else
    actual="$(shasum -a 256 "${file_path}" | awk '{print $1}')"
  fi
  if [ "${expected}" != "${actual}" ]; then
    echo "Checksum mismatch for ${asset_name}: expected ${expected}, got ${actual}" >&2
    exit 1
  fi
}

mkdir -p "${INSTALL_DIR}"

if grep -q " ${ARCHIVE}$" "${TMP_DIR}/checksums.txt"; then
  echo "Downloading ${ARCHIVE} from ${REPO} (${VERSION})"
  curl -fsSL "${BASE_URL}/${ARCHIVE}" -o "${TMP_DIR}/${ARCHIVE}"
  verify_sha "${TMP_DIR}/${ARCHIVE}" "${ARCHIVE}"
  tar -xzf "${TMP_DIR}/${ARCHIVE}" -C "${TMP_DIR}"
  install -m 0755 "${TMP_DIR}/pantheon" "${INSTALL_DIR}/pantheon"
else
  echo "Downloading ${RAW_BIN} from ${REPO} (${VERSION})"
  curl -fsSL "${BASE_URL}/${RAW_BIN}" -o "${TMP_DIR}/${RAW_BIN}"
  verify_sha "${TMP_DIR}/${RAW_BIN}" "${RAW_BIN}"
  install -m 0755 "${TMP_DIR}/${RAW_BIN}" "${INSTALL_DIR}/pantheon"
fi

echo "Installed pantheon ${VERSION} to ${INSTALL_DIR}/pantheon (SHA-256 verified)."
echo "Run 'pantheon init' to configure ~/.config/pantheon/config.toml."
