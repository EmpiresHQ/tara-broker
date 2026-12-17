class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.2.0"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.2.0/tara-broker-darwin-arm64.tar.gz"
      sha256 "f63230a91ea7e73d6e50988090a1c4e14be31c059d27416a31c2b49e8e459caf"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.2.0/tara-broker-darwin-amd64.tar.gz"
      sha256 "fba677ae72b85457be36ce1726f177a92668277ce5a4e258f6ef6b05b019f651"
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
