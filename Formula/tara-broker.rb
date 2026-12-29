class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.4.0"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.4.0/tara-broker-darwin-arm64.tar.gz"
      sha256 "f0dbc5f9c41287b902c25e2afb88e3d34d90c5606596e0960d69abdfc56e2794"
    end
  end

  # There is no build for Intel Macs.
  depends_on arch: :arm64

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
