class Pantheon < Formula
  desc "Kubernetes-native AI operating system CLI and interactive Cyber-Roman TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "1.8.1"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "4e049a9c04d0a5830904bfd177de8da5049dd28b3570ae485d69caa8ff181eb6"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "e7f5ae346cb5f99d457c3cd1f51e0cd3776ba70f2ac40694ac56a28408e1e264"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "cc5a678e9230f8a4fffb7e3624149848a1939cd214ad8935e8765b25c36ac5c5"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "bddbb29e3309b556c385060e086a000532fef5a0a3d08f66d6c38944d9a6e4d1"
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
