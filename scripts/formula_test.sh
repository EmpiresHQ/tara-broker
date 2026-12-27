#!/bin/sh
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
formula="$here/formula.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

fail() {
	printf 'formula_test: %s\n' "$*" >&2
	exit 1
}

arm_sha=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
intel_sha=fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210
tag=v1.2.3
base="https://github.com/EmpiresHQ/tara-broker/releases/download/$tag"
arm_url="$base/tara-broker-darwin-arm64.tar.gz"
intel_url="$base/tara-broker-darwin-amd64.tar.gz"

cat > "$tmp/SHA256SUMS" <<SUM
$arm_sha  tara-broker-darwin-arm64.tar.gz
$intel_sha  tara-broker-darwin-amd64.tar.gz
$intel_sha  tara-broker-linux-amd64.tar.gz
SUM

out=$(sh "$formula" "$tag" "$tmp/SHA256SUMS") || fail "formula.sh failed on the sample SHA256SUMS"
printf '%s\n' "$out" > "$tmp/formula.rb"

grep -Fq 'class TaraBroker < Formula' "$tmp/formula.rb" ||
	fail "the formula does not define class TaraBroker"
grep -Fq 'version "1.2.3"' "$tmp/formula.rb" ||
	fail "the formula version is not 1.2.3"
grep -Fq 'def install' "$tmp/formula.rb" ||
	fail "the formula has no install method"
grep -Fq 'bin.install "tara-brokerd"' "$tmp/formula.rb" ||
	fail "the formula does not install tara-brokerd into bin"
grep -Fq 'prefix.install "Tara.app"' "$tmp/formula.rb" ||
	fail "the formula does not install Tara.app into the keg"
grep -Fq 'def caveats' "$tmp/formula.rb" ||
	fail "the formula has no caveats for opening Tara"
grep -Fq 'open "$(brew --prefix)/opt/tara-broker/Tara.app"' "$tmp/formula.rb" ||
	fail "the formula caveats do not say how to open Tara the first time"
if grep -Fqi 'notar' "$tmp/formula.rb"; then
	fail "the formula mentions notarization; that belongs only in the docs"
fi
grep -Fq 'service do' "$tmp/formula.rb" ||
	fail "the formula has no service block"
grep -Fq 'run [opt_bin/"tara-brokerd", "run"]' "$tmp/formula.rb" ||
	fail "the formula service command is wrong"
grep -Fq 'keep_alive true' "$tmp/formula.rb" ||
	fail "the formula service is not kept alive"
if [ "$(grep -Fc 'log_path var/"log/tara-brokerd.log"' "$tmp/formula.rb")" -lt 1 ]; then
	fail "the formula has no log_path"
fi
if [ "$(grep -Fc 'error_log_path var/"log/tara-brokerd.log"' "$tmp/formula.rb")" -lt 1 ]; then
	fail "the formula has no error_log_path"
fi
grep -Fq 'test do' "$tmp/formula.rb" ||
	fail "the formula has no test block"
grep -Fq 'system bin/"tara-brokerd", "version"' "$tmp/formula.rb" ||
	fail "the formula test does not run tara-brokerd version"

awk -v url="$arm_url" -v sum="$arm_sha" '
	index($0, "url \"" url "\"") { getline; if (index($0, "sha256 \"" sum "\"") > 0) found = 1 }
	END { exit !found }
' "$tmp/formula.rb" || fail "the arm url and its sha256 are not paired correctly"

awk -v url="$intel_url" -v sum="$intel_sha" '
	index($0, "url \"" url "\"") { getline; if (index($0, "sha256 \"" sum "\"") > 0) found = 1 }
	END { exit !found }
' "$tmp/formula.rb" || fail "the intel url and its sha256 are not paired correctly"

cat > "$tmp/missing" <<SUM
$arm_sha  tara-broker-darwin-arm64.tar.gz
SUM
if sh "$formula" "$tag" "$tmp/missing" >/dev/null 2>&1; then
	fail "formula.sh accepted a SHA256SUMS file without the intel sum"
fi

if command -v ruby >/dev/null 2>&1; then
	ruby -c "$tmp/formula.rb" >/dev/null || fail "ruby -c rejected the formula"
fi

printf 'formula_test: ok\n'
