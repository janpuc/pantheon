class Pantheon < Formula
  desc "Kubernetes-native AI operating system CLI and interactive Cyber-Roman TUI"
  homepage "https://github.com/janpuc/pantheon"
  version "1.5.1"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_arm64.tar.gz"
      sha256 "6443f7295edb89e00819a4fb839b759b1f4a8c92e0156aaf2d7327511ff76945"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_darwin_amd64.tar.gz"
      sha256 "d44b5a0b181c42a902ed874a43252f3c598f791ad47f6876f5d5f16648c3d344"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_arm64.tar.gz"
      sha256 "3d13371b1cc37d39180454c927b62354ca82896d8992e7cc4cc9ac4d0fdf9f10"
    end
    on_intel do
      url "https://github.com/janpuc/pantheon/releases/download/v#{version}/pantheon_v#{version}_linux_amd64.tar.gz"
      sha256 "ff06c16b387005f802212cea8347499b3ac6c2dd51e8b8b0051e9673d61bf3b7"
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
