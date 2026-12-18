class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.7"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.7/tara-broker-darwin-arm64.tar.gz"
      sha256 "69df0d45da31537362a4f33acde75dd3f845b08660aac273b7d1a3e3a0798cfc"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.7/tara-broker-darwin-amd64.tar.gz"
      sha256 "120eabea17a77940d3342d4ff07417677019d979f996435b6ed3f408a776958e"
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
