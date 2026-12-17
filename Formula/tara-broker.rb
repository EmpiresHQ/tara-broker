class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.2"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.2/tara-broker-darwin-arm64.tar.gz"
      sha256 "4c5b1fefa6b56cc56a5f2425a62062631054ba13e05197bd8e6650db7d1cf333"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.2/tara-broker-darwin-amd64.tar.gz"
      sha256 "880024c957f955ba0e1b9987416433344eaaa1f8d58949b64db874206be9f7b6"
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
