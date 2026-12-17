class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.0"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.0/tara-broker-darwin-arm64.tar.gz"
      sha256 "36d71cba39755be5e2a22c71077e423605dcbb6ea243dc13079788e5335b19d4"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.0/tara-broker-darwin-amd64.tar.gz"
      sha256 "7674edf36446149526afc2ed79ca50703882c2e57bab991bf560f64d84cf6e3e"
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
