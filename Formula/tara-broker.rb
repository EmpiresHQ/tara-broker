class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "0.3.3"

  on_macos do
    on_arm do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.3/tara-broker-darwin-arm64.tar.gz"
      sha256 "f98c549cb9bd13ac3091be63a88aaa4577833453e088a6c48ab9a1309fcc2df9"
    end
    on_intel do
      url "https://github.com/EmpiresHQ/tara-broker/releases/download/v0.3.3/tara-broker-darwin-amd64.tar.gz"
      sha256 "d8ddfd3710b2ba227f055224f3475a50342e89470757772842ed2b9f9415097f"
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
