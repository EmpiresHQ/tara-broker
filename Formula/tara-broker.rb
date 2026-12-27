class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.13"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.13/tara-broker-darwin-arm64.tar.gz"
      sha256 "abe03c383574ea89ed0a301ac04e0992b31c57799117571248fc3c649079faa3"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.13/tara-broker-darwin-amd64.tar.gz"
      sha256 "30c84358d1ac6c448d94a34e9583da0436ef63718a928da1e12b63b2414332fe"
    end
  end

  def install
    bin.install "tara-brokerd"
    prefix.install "Tara.app"
  end

  def caveats
    <<~EOS
      Open Tara the first time with:
        open "$(brew --prefix)/opt/tara-broker/Tara.app"
    EOS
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
