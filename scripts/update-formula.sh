#!/bin/sh
set -eu

if [ "$#" -lt 2 ]; then
  echo "Usage: $0 <version-without-v> <checksums.txt> [formula-path]" >&2
  exit 1
fi

VERSION="${1#v}"
CHECKSUMS="$2"
FORMULA="${3:-Formula/pantheon.rb}"

lookup_sha() {
  asset="pantheon_v${VERSION}_${1}.tar.gz"
  sha="$(awk -v f="$asset" '$2 == f {print $1}' "$CHECKSUMS")"
  if [ -z "$sha" ]; then
    echo "Missing checksum for ${asset} in ${CHECKSUMS}" >&2
    exit 1
  fi
  printf '%s' "$sha"
}

SHA_DARWIN_ARM64="$(lookup_sha darwin_arm64)"
SHA_DARWIN_AMD64="$(lookup_sha darwin_amd64)"
SHA_LINUX_ARM64="$(lookup_sha linux_arm64)"
SHA_LINUX_AMD64="$(lookup_sha linux_amd64)"

mkdir -p "$(dirname "$FORMULA")"
cat >"$FORMULA" <<EOF
class Pantheon < Formula
  desc "Kubernetes-native AI operating system CLI and interactive Cyber-Roman TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "${VERSION}"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "${SHA_DARWIN_ARM64}"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "${SHA_DARWIN_AMD64}"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "${SHA_LINUX_ARM64}"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "${SHA_LINUX_AMD64}"
    end
  end

  def install
    bin.install "pantheon"
    generate_completions_from_executable(bin/"pantheon", "completion", shells: [:bash, :zsh, :fish])
  end

  test do
    assert_match "pantheon", shell_output("#{bin}/pantheon version")
  end
end
EOF

echo "Updated ${FORMULA} for v${VERSION}"
