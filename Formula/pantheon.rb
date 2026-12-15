class Pantheon < Formula
  desc "Kubernetes-native AI workspace CLI and interactive TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "1.23.0"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "e710205ce4bb1176b9a7229d54cb2042282f374aa04eacb43f9871634c1487be"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "50f561c1053ed240ffb10a5aaa52ad9a1aad376818a1d5175320b56efd9141c8"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "131c097c411c8e208505491519b0af53581483d9c7436ed557093f7282c33491"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "c8919be7fd4e2ac36809a16f77e14e7b82007d7850046f350e13bc93f8e52ba6"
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
