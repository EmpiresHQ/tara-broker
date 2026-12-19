class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.8"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.8/tara-broker-darwin-arm64.tar.gz"
      sha256 "c7912f263af27b9dcdd869690fb0cfa1f921523e3adbb3a21b9e254fcc882d2a"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.8/tara-broker-darwin-amd64.tar.gz"
      sha256 "73831a082bb8f4f2910d38eec5a9171089271fc6aa7b9982497c17e76c89235b"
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
