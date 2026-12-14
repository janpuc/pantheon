#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SITE_PUBLIC="${ROOT_DIR}/site/public"

mkdir -p "${SITE_PUBLIC}"

CHART_VER="$(awk '/^version:/{print $2; exit}' "${ROOT_DIR}/charts/pantheon/Chart.yaml")"
if [ -z "${CHART_VER}" ]; then
  CHART_VER="0.0.0"
fi
APP_VER="v${CHART_VER}"

echo "Syncing OpenAPI 3.1.0 (${APP_VER}) -> site/public/openapi.json"
(
  cd "${ROOT_DIR}"
  go run -ldflags "-X main.version=${APP_VER}" ./cmd/pantheond --dump-openapi > "${SITE_PUBLIC}/openapi.json"
)

echo "Syncing installer and brand assets -> site/public/"
cp "${ROOT_DIR}/scripts/install.sh" "${SITE_PUBLIC}/install.sh"
cp "${ROOT_DIR}/docs/banner.jpg" "${SITE_PUBLIC}/banner.jpg"
if [ -f "${ROOT_DIR}/docs/hero-backdrop.jpg" ]; then
  cp "${ROOT_DIR}/docs/hero-backdrop.jpg" "${SITE_PUBLIC}/hero-backdrop.jpg"
fi
cp "${ROOT_DIR}/web/public/icon.svg" "${SITE_PUBLIC}/icon.svg"
cp "${ROOT_DIR}/web/public/favicon.ico" "${SITE_PUBLIC}/favicon.ico"
cp "${ROOT_DIR}/web/public/apple-touch-icon.png" "${SITE_PUBLIC}/apple-touch-icon.png"
cp "${ROOT_DIR}/web/public/icon-192.png" "${SITE_PUBLIC}/icon-192.png"
cp "${ROOT_DIR}/web/public/icon-512.png" "${SITE_PUBLIC}/icon-512.png"

echo "Done syncing site assets."
