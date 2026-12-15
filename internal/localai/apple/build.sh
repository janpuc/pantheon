#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT_OBJ="${SCRIPT_DIR}/PantheonAppleAI.o"
OUT_LIB="${SCRIPT_DIR}/libpantheon_apple_ai.a"

echo "Building ${OUT_LIB} for arm64-apple-macos15.0..."
swiftc -emit-object -parse-as-library -O \
  -target arm64-apple-macos15.0 \
  -module-name PantheonAppleAI \
  -o "${OUT_OBJ}" \
  "${SCRIPT_DIR}/PantheonAppleAI.swift"

rm -f "${OUT_LIB}"
ar rcs "${OUT_LIB}" "${OUT_OBJ}"
rm -f "${OUT_OBJ}"
ls -lh "${OUT_LIB}"
