#!/bin/sh
set -eu

fail() {
    echo "bundle check: $*" >&2
    exit 1
}

if [ "$#" -ne 1 ]; then
    fail "usage: sh scripts/check-bundle.sh <Tara.app>"
fi

app="$1"
contents="$app/Contents"
plist="$contents/Info.plist"
resources="$contents/Resources"

[ -f "$plist" ] || fail "missing $plist"
icon_name=$(plutil -extract CFBundleIconFile raw -o - "$plist" 2>/dev/null) ||
    fail "CFBundleIconFile is missing from $plist"
[ -n "$icon_name" ] || fail "CFBundleIconFile is empty"
case "$icon_name" in
    */*)
        fail "CFBundleIconFile must name a file in Contents/Resources"
        ;;
esac

icon="$resources/$icon_name"
[ -f "$icon" ] || fail "CFBundleIconFile names $icon_name, but $icon is missing"
[ -s "$icon" ] || fail "$icon is empty"

tmp=$(mktemp -d "${TMPDIR:-/tmp}/tara-icon-check.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

iconutil -c iconset "$icon" -o "$tmp/Icon.iconset" ||
    fail "$icon does not decode as an icon"
if ! find "$tmp/Icon.iconset" -type f -name 'icon_*.png' | grep -q .; then
    fail "$icon decoded without any PNG images"
fi
