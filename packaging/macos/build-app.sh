#!/usr/bin/env bash
# Agatha.app'i bu Mac'te derler ve zip'ler. İndirme yapmaz; Go ve Xcode komut
# satırı araçları yeter.
#
#   packaging/macos/build-app.sh             dist/build.noindex/Agatha.app + dist/Agatha-<sürüm>-macos-<mimari>.zip
#   packaging/macos/build-app.sh --install   ayrıca ~/Applications'a kurar; açıksa kapatıp yenisini açar
#
# AGENTD_BUILD_VERSION: agentd --version çıktısı (make verir).
set -euo pipefail

die() { echo "HATA: $*" >&2; exit 1; }
[ "$(uname -s)" = Darwin ] || die "Agatha.app yalnızca macOS'ta derlenir; diğer sistemler için: make dist"
case "${1:-}" in "" | --install) ;; *) die "bilinmeyen seçenek: $1" ;; esac
for c in go swiftc codesign plutil sips iconutil ditto; do
    command -v "$c" >/dev/null || die "$c yok (Xcode komut satırı araçları: xcode-select --install)"
done

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
VER="$(tr -d '[:space:]' < "$ROOT/VERSION")"
[[ "$VER" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "VERSION geçersiz: '$VER'"
BUILD="${AGENTD_BUILD_VERSION:-$VER}"
ARCH="$(uname -m)"
ID=io.github.syhgorath.agatha
# ".noindex": Spotlight derleme kopyasını ikinci bir Agatha olarak göstermesin.
APP="$ROOT/dist/build.noindex/Agatha.app"
ZIP="$ROOT/dist/Agatha-$VER-macos-$ARCH.zip"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

rm -rf "$APP" "$ZIP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"

echo "▸ agentd ($BUILD)"
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=$BUILD" -o "$APP/Contents/MacOS/agentd" ./cmd/agentd)

echo "▸ pencere"
swiftc -parse-as-library -O -target "$ARCH-apple-macosx14.0" -o "$APP/Contents/MacOS/Agatha" "$HERE/Agatha.swift" "$HERE/Notices.swift"

echo "▸ simge"
swift "$HERE/icon.swift" "$TMP/icon.png"
mkdir "$TMP/AppIcon.iconset"
for s in 16 32 128 256 512; do
    sips -z "$s" "$s" "$TMP/icon.png" --out "$TMP/AppIcon.iconset/icon_${s}x${s}.png" >/dev/null
    sips -z $((s * 2)) $((s * 2)) "$TMP/icon.png" --out "$TMP/AppIcon.iconset/icon_${s}x${s}@2x.png" >/dev/null
done
iconutil -c icns "$TMP/AppIcon.iconset" -o "$APP/Contents/Resources/AppIcon.icns"
cp "$ROOT/LICENSE" "$APP/Contents/Resources/"

cat > "$APP/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleDevelopmentRegion</key><string>tr</string>
    <key>CFBundleExecutable</key><string>Agatha</string>
    <key>CFBundleIconFile</key><string>AppIcon</string>
    <key>CFBundleIdentifier</key><string>$ID</string>
    <key>CFBundleInfoDictionaryVersion</key><string>6.0</string>
    <key>CFBundleName</key><string>Agatha</string>
    <key>CFBundlePackageType</key><string>APPL</string>
    <key>CFBundleShortVersionString</key><string>$VER</string>
    <key>CFBundleVersion</key><string>$VER</string>
    <key>LSMinimumSystemVersion</key><string>14.0</string>
    <key>LSApplicationCategoryType</key><string>public.app-category.developer-tools</string>
    <key>NSAppTransportSecurity</key><dict><key>NSAllowsLocalNetworking</key><true/></dict>
    <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
PLIST
plutil -lint "$APP/Contents/Info.plist" >/dev/null

# Bu Mac'te çalışması için yerel (ad-hoc) imza yeter; Apple hesabı istemez.
codesign --force -s - "$APP/Contents/MacOS/agentd" 2>/dev/null
codesign --force -s - "$APP" 2>/dev/null
codesign --verify --deep --strict "$APP" || die "imza doğrulanamadı"
ditto -c -k --keepParent "$APP" "$ZIP"
echo "✅ $APP"
echo "✅ $ZIP"

[ "${1:-}" = --install ] || exit 0

DEST="$HOME/Applications/Agatha.app"
running() { pgrep -xf "$DEST/Contents/MacOS/Agatha" >/dev/null; }
if [ -e "$DEST" ] && [ "$(plutil -extract CFBundleIdentifier raw "$DEST/Contents/Info.plist" 2>/dev/null)" != "$ID" ]; then
    die "$DEST başka bir uygulama; dokunulmadı"
fi
WAS=0
if running; then
    WAS=1
    echo "▸ açık Agatha kapatılıyor (çalışan oturum varsa uygulama sorar)"
    osascript -e "tell application \"$DEST\" to quit" >/dev/null 2>&1 || true
    for _ in $(seq 1 150); do running || break; sleep 0.2; done
    running && die "Agatha kapanmadı; kendin kapatıp yeniden dene. Kurulu sürüm değişmedi."
fi
mkdir -p "$HOME/Applications"
rm -rf "$DEST"
ditto "$APP" "$DEST"
echo "✅ $DEST"
[ "$WAS" = 0 ] || open "$DEST"
