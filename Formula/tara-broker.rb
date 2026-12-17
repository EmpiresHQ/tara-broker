class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.1"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.1/tara-broker-darwin-arm64.tar.gz"
      sha256 "0ca2e7b3f2072c2d5cf22f59204c5d73e403125f4255c94c9e77241d68fda9cd"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.1/tara-broker-darwin-amd64.tar.gz"
      sha256 "715842b18482c7fedeaeb258079559cac0f6f6a3f0645117aaf9d7dc0582a101"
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
