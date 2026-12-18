class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.6"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.6/tara-broker-darwin-arm64.tar.gz"
      sha256 "5e99ea7fcefd197f3c364ea960590264afe1896d1136ff028beee8fde7503b97"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.6/tara-broker-darwin-amd64.tar.gz"
      sha256 "51e27d7d899b610255e377a406553cfe3e38e484b1c4f274d898c9c59913873f"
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
