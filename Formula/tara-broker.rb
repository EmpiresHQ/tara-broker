class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.12"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.12/tara-broker-darwin-arm64.tar.gz"
      sha256 "fe1296b3d554b5f3665422c0525ac645883f5ed0761e09416d3404a6a9f9f061"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.12/tara-broker-darwin-amd64.tar.gz"
      sha256 "da701e3b382891aec340bcfbde0e23e001cfd656ab1a48cfb9923887578fcd30"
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
