#!/bin/sh
# Builds, tests and checks Tara.app for the macOS CI jobs.
set -eu

fail() {
    printf 'ci-app: %s\n' "$*" >&2
    exit 1
}

if [ "$#" -ne 2 ]; then
    printf 'usage: ci-app.sh <version> <amd64|arm64>\n' >&2
    exit 2
fi

version=$1
arch=$2
[ -n "$version" ] || fail "the version is empty"

case "$arch" in
    arm64) swift_arch=arm64 ;;
    amd64|x86_64) swift_arch=x86_64 ;;
    *) fail "unsupported architecture: $arch (want amd64 or arm64)" ;;
esac

[ "$(uname -s)" = Darwin ] || fail "this script runs on macOS"

cd "$(dirname "$0")/../.."

sw_vers
swift --version

(
    cd macos
    swift build
    swift test
    sh scripts/make-app.sh "$version" "$swift_arch"
)

app="macos/.build/app/Tara.app"
codesign --verify --strict --verbose=2 "$app"
printf '%s\n' "$app"
