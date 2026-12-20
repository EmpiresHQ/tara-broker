class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.9"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.9/tara-broker-darwin-arm64.tar.gz"
      sha256 "2bb4528d95fb106ab8007e230cf737907899228fbbcaf6a5a6e322c13470b318"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.9/tara-broker-darwin-amd64.tar.gz"
      sha256 "83855da3b5f667b8de1506167f49d27758c7550c2e9e6895370deebaa2b84867"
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
