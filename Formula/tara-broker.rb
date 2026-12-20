class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.10"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.10/tara-broker-darwin-arm64.tar.gz"
      sha256 "6560eb420c60f13f3aaecc8b76a969214a6264df67289302265109d0bcc36bb1"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.10/tara-broker-darwin-amd64.tar.gz"
      sha256 "cb0234650a0751a1997f1700158d41566e184fc030a4c7913cb3e4c0b050ea12"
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
