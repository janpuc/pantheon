class Pantheon < Formula
  desc "Kubernetes-native AI workspace CLI and interactive TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "2.2.2"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "9fe42eae754a76924fd639435c759487c7af3d59963f096dd7d40d9cb70c7d58"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "874c3086bbd59ecdbbbe882f6ca85112c8d7544dad83f290fb6a679a5b873e00"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "dfcf2d23bcc3cb6aab5c0b813e669ea2b57d1dc3cd0a604df61d014c8f737361"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "49cf0e546ccbde168afeaaaccb72d6382e6d5bcecc6167a180e18bc5d1824307"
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
