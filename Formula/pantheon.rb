class Pantheon < Formula
  desc "Kubernetes-native AI workspace CLI and interactive TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "2.7.0"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "f519edae819c082d8c8d241fa1d2bd49d47072b1e1dd1d04a626ec97e0841a78"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "31959ff1f6dc8e775926b8b4c784e2c597f4de888f932b458c6966ba111e9dbc"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "97b2cafd729329b85b5fd6957f92081c6d4b838c9f6ceeab7fc05836ce436484"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "9325ea6795d911418437ee39ea395ffa5eca6eb2af4e07f5288c3fb194bc7bcb"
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
