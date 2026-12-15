class Pantheon < Formula
  desc "Kubernetes-native AI workspace CLI and interactive TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "1.25.2"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "70076bdc5d12c2af269c2277a849ab741595d53b06b3251d153cd226f5c0d90b"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "35a2085f785d71d9b48c9389ff3741129c2ef7d8ff19e9ef41b011b5cb68b45e"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "1ab6f138e53bbc5d3e42f4c92b10a2a5fdc28cb29142e17ae30e62e18c7f7259"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "96a561e35cfcd3d13c88d340c2daaa651dfdc6173fdb751336fdac630f7b3c30"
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
