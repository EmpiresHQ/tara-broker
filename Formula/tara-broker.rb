class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.4.2"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.4.2/tara-broker-darwin-arm64.tar.gz"
      sha256 "aa6bd8c19c63fd0bae8018a121a37776ba5d1c27644352e8207eaa732bca66bc"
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
