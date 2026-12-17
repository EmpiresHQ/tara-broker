class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.5"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.5/tara-broker-darwin-arm64.tar.gz"
      sha256 "070df83335f8d2457212d86cea31dc2f7c37f660db1077cdf623af995851e8fa"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.5/tara-broker-darwin-amd64.tar.gz"
      sha256 "58ac48ee89593b5cfb4c37371f896b92ca1fed197f6ab706293068817180c9ff"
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
