#!/bin/sh
# formula.sh prints the Homebrew formula for one release tag from the release's
# SHA256SUMS file. It knows the fixed archive names and writes nothing itself.
set -eu

fail() {
	printf 'formula.sh: %s\n' "$*" >&2
	exit 1
}

if [ "$#" -ne 2 ]; then
	printf 'usage: formula.sh <tag> <SHA256SUMS file>\n' >&2
	exit 2
fi

tag=$1
sums_file=$2
[ -n "$tag" ] || fail "the tag is empty"
[ -n "$sums_file" ] || fail "the SHA256SUMS file is empty"
[ -r "$sums_file" ] || fail "cannot read $sums_file"

version=${tag#v}

sum_for() {
	name=$1
	awk -v name="$name" '
		{
			file = $2
			sub(/^\*/, "", file)
			if (file == name) {
				print $1
				found = 1
				exit
			}
		}
		END { if (!found) exit 1 }
	' "$sums_file"
}

arm_file="tara-broker-darwin-arm64.tar.gz"
intel_file="tara-broker-darwin-amd64.tar.gz"

arm_sha=$(sum_for "$arm_file") || fail "no sha256 for $arm_file in $sums_file"
intel_sha=$(sum_for "$intel_file") || fail "no sha256 for $intel_file in $sums_file"
[ -n "$arm_sha" ] || fail "empty sha256 for $arm_file in $sums_file"
[ -n "$intel_sha" ] || fail "empty sha256 for $intel_file in $sums_file"

base="https://github.com/EmpiresHQ/tara-broker/releases/download/$tag"

cat <<EOF
class TaraBroker < Formula
  desc "Sessions with Estonian state portals for AI assistants"
  homepage "https://github.com/EmpiresHQ/tara-broker"
  version "$version"

  on_macos do
    on_arm do
      url "$base/$arm_file"
      sha256 "$arm_sha"
    end
    on_intel do
      url "$base/$intel_file"
      sha256 "$intel_sha"
    end
  end

  def install
    bin.install "tara-brokerd"
    prefix.install "Tara.app"
  end

  def caveats
    <<~EOS
      Open Tara the first time with:
        open "\$(brew --prefix)/opt/tara-broker/Tara.app"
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
EOF
