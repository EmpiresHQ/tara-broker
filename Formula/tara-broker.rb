class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.11"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.11/tara-broker-darwin-arm64.tar.gz"
      sha256 "11a90d344400395dff15d7b553cf4ef5b21516624f3bddca718da4ee6fcc3037"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.11/tara-broker-darwin-amd64.tar.gz"
      sha256 "9c3b09070b6b56aa1229315e29673ec84f8ce1d6c9a769f6d4c09398627f9957"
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
