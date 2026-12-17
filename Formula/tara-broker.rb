class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.4"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.4/tara-broker-darwin-arm64.tar.gz"
      sha256 "1fea13399a083181c92b6466930c38f4bbe3ae2694e1573b94c6295060b7483d"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.4/tara-broker-darwin-amd64.tar.gz"
      sha256 "2f337dbe543a1dcecc1a8400dfac26a6f9889aef8f5d525380633c167c3f57ba"
    end
  end

  def install
    bin.install "tara-brokerd"
  end

  service do
    run [opt_bin/"tara-brokerd", "run"]
    keep_alive true
    log_path var/"log/tara-brokerd.log"
    error_log_path var/"log/tara-brokerd.log"
  end

  test do
    system bin/"tara-brokerd", "version"
  end
end
