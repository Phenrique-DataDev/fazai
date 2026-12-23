#!/bin/bash
# Builds Fazai.app for Intel and Apple silicon, and a zip of it. It needs Go and the Command Line Tools,
# not Xcode. It never opens the app, installs it or notarizes it.
#
#   scripts/macos/build.sh                  # dist/macos/Fazai.app and fazai-<version>-macos.zip
#   scripts/macos/build.sh --out <folder>   # relative to your current folder
#
# The app gets an ad-hoc signature, which needs no certificate. To sign with one of yours, name it:
#
#   FAZAI_SIGN_IDENTITY="My certificate" scripts/macos/build.sh
#
# codesign then looks for that certificate in your keychain and macOS may ask you to allow it. The
# script itself never reads or changes a keychain.
set -euo pipefail
export LC_ALL=C

fail() {
  echo "build.sh: $*" >&2
  exit 1
}

min_macos=14.0
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
out="$root/dist/macos"
while [ $# -gt 0 ]; do
  case $1 in
    --out)
      [ $# -ge 2 ] && [ -n "$2" ] || fail "--out needs a folder"
      out=$2
      shift 2
      ;;
    -h | --help)
      sed -n '2,14s/^# \{0,1\}//p' "${BASH_SOURCE[0]}"
      exit 0
      ;;
    *) fail "unknown argument: $1" ;;
  esac
done
[ "$(uname -s)" = Darwin ] || fail "the macOS app can only be built on macOS"
identity=${FAZAI_SIGN_IDENTITY:--}

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
cd "$root"

# The same version as the Makefile and the Windows script. It ends up inside -ldflags, so nothing
# but a plain describe string may pass: a space could add linker flags.
version=$(git describe --tags --always --dirty 2>/dev/null) || version=dev
[[ $version =~ ^[0-9A-Za-z][0-9A-Za-z._+-]{0,127}$ ]] || fail "git describe printed an unexpected version: $version"
# macOS wants plain numbers in Info.plist: those of the tag, or 0.0.0 when there is none.
numbers=0.0.0
if [[ $version =~ ^v?([0-9]+\.[0-9]+(\.[0-9]+)?)(-|$) ]]; then
  numbers=${BASH_REMATCH[1]}
fi

work=$(mktemp -d "$out/.build.XXXXXX")
trap 'rm -rf "$work"' EXIT
app="$work/Fazai.app"
bin="$app/Contents/MacOS/fazai"
resources="$app/Contents/Resources"
mkdir -p "$app/Contents/MacOS" "$resources/extension"

# Apple's linker writes the minimum macOS into the binary; Go's own would write its own minimum.
export CGO_ENABLED=1 CGO_CFLAGS="-O2 -g -mmacosx-version-min=$min_macos"
for arch in amd64 arm64; do
  GOOS=darwin GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X main.version=$version -linkmode=external -extldflags=-mmacosx-version-min=$min_macos" \
    -o "$work/fazai-$arch" ./cmd/fazai
done
lipo -create "$work/fazai-amd64" "$work/fazai-arm64" -output "$bin"
lipo "$bin" -verify_arch x86_64 arm64 || fail "the binary doesn't have both architectures"
# A path of the build machine would carry its user's name.
for path in "$root" "$(go env GOMODCACHE)"; do
  if grep -aqF -- "$path" "$bin"; then
    fail "the binary still contains a local path: $path"
  fi
done

cp packaging/macos/Info.plist "$app/Contents/Info.plist"
plutil -replace CFBundleShortVersionString -string "$numbers" "$app/Contents/Info.plist"
plutil -replace CFBundleVersion -string "$numbers" "$app/Contents/Info.plist"
plutil -lint -s "$app/Contents/Info.plist"

# The icon is the brand mark on the rounded tile macOS icons have.
mark=$(sed -e 's/^<svg[^>]*>//' -e 's/<\/svg>$//' docs/public/mark.svg)
printf '<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 1024 1024"><rect x="100" y="100" width="824" height="824" rx="185" fill="#26262b"/><g transform="translate(160 160) scale(22)">%s</g></svg>\n' \
  "$mark" >"$work/icon.svg"
sips -s format png "$work/icon.svg" --out "$work/icon.png" >/dev/null || fail "sips couldn't draw the icon"
mkdir "$work/fazai.iconset"
for size in 16 32 128 256 512; do
  sips -z $size $size "$work/icon.png" --out "$work/fazai.iconset/icon_${size}x${size}.png" >/dev/null
  sips -z $((size * 2)) $((size * 2)) "$work/icon.png" --out "$work/fazai.iconset/icon_${size}x${size}@2x.png" >/dev/null
done
iconutil -c icns "$work/fazai.iconset" -o "$resources/fazai.icns"

# The browser loads this folder unpacked, so it holds the runtime files only, as in the Linux package.
for f in manifest.json worker.js worker-transport.js commands.js snapshot.js content.js; do
  cp "extension/$f" "$resources/extension/$f"
done
cp LICENSE "$resources/LICENSE"

# The hardened runtime keeps other code from being loaded into a process that can see and control the
# screen. fazai needs no exception from it, so there is no entitlements file. No timestamp: only
# notarized apps need one, and it would send a request to Apple.
xattr -cr "$app"
codesign --force --options runtime --timestamp=none --sign "$identity" "$app"
codesign --verify --strict --deep "$app"

zip="$out/fazai-$version-macos.zip"
# Without extended attributes: they would only add ._ files, and the signature doesn't use them.
ditto -c -k --norsrc --noextattr --noqtn --noacl --keepParent "$app" "$work/app.zip"
rm -rf "$out/Fazai.app"
mv "$app" "$out/Fazai.app"
mv -f "$work/app.zip" "$zip"
echo "built $out/Fazai.app (version $version)"
echo "built $zip"
