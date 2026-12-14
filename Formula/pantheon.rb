class Pantheon < Formula
  desc "Kubernetes-native AI operating system CLI and interactive Cyber-Roman TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "1.11.0"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "de327e461761fbda72804a43037899e48cfd8d19909831119dfa56094c5038ea"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "28cee6ee74e980835c52cf6ed43c481c1e41c0398e5f20f0d813d334d7554d79"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "1ac1cb36e668a708ec9cdbf2e23ac1a11454b206457ccbfeb6c3ba69d15b55e8"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "34f2d78689946d5cf6ab5939b4774b607d168496cd4bfd01989e6dfa5d365e0c"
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
