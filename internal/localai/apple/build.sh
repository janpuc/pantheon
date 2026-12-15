#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT_ASM="${SCRIPT_DIR}/PantheonAppleAI.raw.s"
OUT_ASM_CLEAN="${SCRIPT_DIR}/PantheonAppleAI.s"
OUT_OBJ="${SCRIPT_DIR}/PantheonAppleAI.o"
OUT_LIB="${SCRIPT_DIR}/libpantheon_apple_ai.a"

cleanup() {
  rm -f "${OUT_ASM}" "${OUT_ASM_CLEAN}" "${OUT_OBJ}"
}
trap cleanup EXIT

echo "Building ${OUT_LIB} for arm64-apple-macos15.0..."
swiftc -emit-assembly -parse-as-library -O \
  -target arm64-apple-macos15.0 \
  -module-name PantheonAppleAI \
  -o "${OUT_ASM}" \
  "${SCRIPT_DIR}/PantheonAppleAI.swift"

# Strip Swift 6's __LLVM,__swift_modhash metadata section so Go's CGO Mach-O
# security scanner (which rejects all __LLVM sections as LTO bitcode) accepts the archive.
python3 - "${OUT_ASM}" "${OUT_ASM_CLEAN}" <<'PY'
import re, sys

src, dst = sys.argv[1], sys.argv[2]
start_llvm = re.compile(r"^\s*\.section\s+__LLVM\b")
end_block = re.compile(
    r"^\s*\.(section|text|data|const|const_data|cstring|literal\d+|mod_init_func|mod_term_func|linker_option|subsections_via_symbols)\b"
)

skipping = False
skipped_lines = 0
with open(src, "r", encoding="utf-8") as fin, open(dst, "w", encoding="utf-8") as fout:
    for line in fin:
        if skipping:
            if end_block.match(line):
                skipping = False
                if start_llvm.match(line):
                    skipping = True
                    skipped_lines += 1
                    continue
                fout.write(line)
            else:
                skipped_lines += 1
        else:
            if start_llvm.match(line):
                skipping = True
                skipped_lines += 1
            else:
                fout.write(line)
print(f"Stripped {skipped_lines} __LLVM metadata assembly line(s)")
PY

xcrun clang -c -target arm64-apple-macos15.0 -o "${OUT_OBJ}" "${OUT_ASM_CLEAN}"

if otool -l "${OUT_OBJ}" | grep -q "__LLVM"; then
  echo "ERROR: __LLVM section still present in ${OUT_OBJ}"
  exit 1
fi

rm -f "${OUT_LIB}"
ar rcs "${OUT_LIB}" "${OUT_OBJ}"
ls -lh "${OUT_LIB}"
