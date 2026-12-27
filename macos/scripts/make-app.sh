#!/bin/sh
set -eu

cd "$(dirname "$0")/.."

version="${1:-0.0.0}"
version="${version#v}"
if [ -z "$version" ]; then
    version="0.0.0"
fi
arch="${2:-arm64}"
case "$arch" in
    arm64|x86_64) ;;
    *)
        echo "usage: sh scripts/make-app.sh [version] [arm64|x86_64]" >&2
        exit 1
        ;;
esac

app=".build/app/Tara.app"
contents="$app/Contents"
work=".build/icon-work"

trap 'rm -rf "$work"' EXIT HUP INT TERM

swift build -c release --arch "$arch"
bin_dir="$(swift build -c release --arch "$arch" --show-bin-path)"

rm -rf "$app"
mkdir -p "$contents/MacOS" "$contents/Resources"

cp "$bin_dir/Tara" "$contents/MacOS/Tara"
chmod 755 "$contents/MacOS/Tara"

rm -rf "$work"
mkdir -p "$work/Tara.iconset"
if ! swift scripts/make-icon.swift "$work/Tara.iconset"; then
    echo "make-app: could not make the app icon" >&2
    exit 1
fi
if ! iconutil -c icns "$work/Tara.iconset" -o "$contents/Resources/Tara.icns"; then
    echo "make-app: could not build Tara.icns" >&2
    exit 1
fi

cat > "$contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleIdentifier</key>
    <string>com.empireshq.tara</string>
    <key>CFBundleName</key>
    <string>Tara</string>
    <key>CFBundleDisplayName</key>
    <string>Tara</string>
    <key>CFBundleExecutable</key>
    <string>Tara</string>
    <key>CFBundleIconFile</key>
    <string>Tara.icns</string>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleShortVersionString</key>
    <string>${version}</string>
    <key>CFBundleVersion</key>
    <string>${version}</string>
    <key>CFBundleInfoDictionaryVersion</key>
    <string>6.0</string>
    <key>LSMinimumSystemVersion</key>
    <string>13.0</string>
    <key>LSUIElement</key>
    <true/>
</dict>
</plist>
EOF

plutil -lint "$contents/Info.plist" >/dev/null
if ! sh scripts/check-bundle.sh "$app"; then
    echo "make-app: bundle check failed" >&2
    exit 1
fi
codesign --force --sign - --timestamp=none "$app"
codesign --verify --strict --verbose=2 "$app"
echo "$app"
