class Pantheon < Formula
  desc "Kubernetes-native AI workspace CLI and interactive TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "1.40.0"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "b58dbfa5ea16ae3d3d76c813bb431b554e92c6f7395b55fb559ec22c20df1efe"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "9b0d022ec4b609304f53dd7a6d185561720ef06da94696fb9e7549934a1082ee"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "3f7e1b28e3cd851c40ee5c0bc0acbf00c8b49538d6d1e9c94da0edecbab62573"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "ec8a997b153727e5d9076110c1bfb1636b4f2e2b37b10f02cd9ef69838d69e41"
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
