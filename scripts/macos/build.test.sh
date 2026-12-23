#!/bin/bash
# Tests for build.sh with go, git and codesign replaced by stand-ins: fazai isn't compiled and no
# certificate or keychain is looked up. The other tools are the real ones. Everything happens in a
# temporary checkout whose path has spaces. Exits 1 when a case fails.
#
#   scripts/macos/build.test.sh
set -uo pipefail
export LC_ALL=C

source_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/fazai build test.XXXXXX")
tmp=$(cd "$tmp" && pwd -P)
trap 'rm -rf "$tmp"' EXIT
root="$tmp/check out"
fakes="$tmp/fakes"
export FAKE_LOG="$tmp/log" FAKE_MODCACHE="$tmp/mod cache" FAKE_VERSION FAKE_LEAK
unset FAZAI_SIGN_IDENTITY

mkdir -p "$fakes" "$root/scripts/macos" "$root/packaging/macos" "$root/docs/public" "$root/extension"
cp "$source_root/scripts/macos/build.sh" "$root/scripts/macos/"
cp "$source_root/packaging/macos/Info.plist" "$root/packaging/macos/"
cp "$source_root/docs/public/mark.svg" "$root/docs/public/"
cp "$source_root/extension/"*.js* "$root/extension/"
cp "$source_root/LICENSE" "$root/"

cat >"$fakes/git" <<'FAKE'
#!/bin/bash
[ -n "$FAKE_VERSION" ] || exit 128
echo "$FAKE_VERSION"
FAKE
cat >"$fakes/go" <<'FAKE'
#!/bin/bash
if [ "$1" = env ]; then echo "$FAKE_MODCACHE"; exit; fi
echo "go GOOS=$GOOS GOARCH=$GOARCH CGO_ENABLED=$CGO_ENABLED $*" >>"$FAKE_LOG"
while [ "$1" != -o ]; do shift; done
arch=$GOARCH
[ "$arch" = amd64 ] && arch=x86_64
printf 'const char leak[] = "%s"; int main(void) { return leak[0] == 1; }\n' "$FAKE_LEAK" |
  /usr/bin/clang -arch "$arch" -x c - -o "$2"
FAKE
# Only an ad-hoc signature is really made.
cat >"$fakes/codesign" <<'FAKE'
#!/bin/bash
echo "codesign $*" >>"$FAKE_LOG"
if [ -n "${FAZAI_SIGN_IDENTITY:-}" ]; then exit 0; fi
exec /usr/bin/codesign "$@"
FAKE
cat >"$fakes/security" <<'FAKE'
#!/bin/bash
echo "security $*" >>"$FAKE_LOG"
FAKE
chmod +x "$fakes"/*

failures=0
check() { # check <what> <command...>
  local what=$1
  shift
  if ! "$@" >/dev/null 2>&1; then
    echo "FAIL: $what"
    failures=$((failures + 1))
  fi
}
refuse() { ! "$@"; }
build() {
  : >"$FAKE_LOG"
  PATH="$fakes:$PATH" "$root/scripts/macos/build.sh" "$@" >"$tmp/output" 2>&1
}
plist() { [ "$(plutil -extract "$1" raw -o - "$app/Contents/Info.plist")" = "$2" ]; }
logged() { grep -qF -- "$1" "$FAKE_LOG"; }
said() { grep -qF -- "$1" "$tmp/output"; }

out="$root/dist/macos"
app="$out/Fazai.app"
FAKE_VERSION=v1.2.3-4-gabcdef0 FAKE_LEAK=
check "a plain build works" build
check "both architectures" lipo "$app/Contents/MacOS/fazai" -verify_arch x86_64 arm64
for arch in amd64 arm64; do
  check "$arch build settings" logged "go GOOS=darwin GOARCH=$arch CGO_ENABLED=1 build -trimpath"
done
check "version in the binary" logged "-X main.version=v1.2.3-4-gabcdef0 "
check "minimum macOS in the binary" logged "-extldflags=-mmacosx-version-min=14.0"
check "short version" plist CFBundleShortVersionString 1.2.3
check "bundle version" plist CFBundleVersion 1.2.3
check "minimum macOS" plist LSMinimumSystemVersion 14.0
check "no Dock icon" plist LSUIElement true
check "executable name" plist CFBundleExecutable fazai
check "identifier" plist CFBundleIdentifier io.github.nathabonfim59.fazai
check "folder usage text" plutil -extract NSDocumentsFolderUsageDescription raw "$app/Contents/Info.plist"
check "no microphone request" refuse plutil -extract NSMicrophoneUsageDescription raw "$app/Contents/Info.plist"
check "icon" test -s "$app/Contents/Resources/fazai.icns"
check "extension" test -f "$app/Contents/Resources/extension/manifest.json"
check "no extension tests" refuse ls "$app/Contents/Resources/extension/"*.test.js
check "ad-hoc signature" logged "--options runtime --timestamp=none --sign - "
check "signature is valid" /usr/bin/codesign --verify --strict --deep "$app"
check "hardened runtime" bash -c '/usr/bin/codesign -dv "$1" 2>&1 | grep -q "flags=.*adhoc,runtime"' _ "$app"
mkdir "$tmp/unzipped"
check "zip unpacks" ditto -x -k "$out/fazai-v1.2.3-4-gabcdef0-macos.zip" "$tmp/unzipped"
check "the zipped app is valid" /usr/bin/codesign --verify --strict --deep "$tmp/unzipped/Fazai.app"
check "nothing else is left" test "$(ls -A "$out" | wc -l)" -eq 2

export FAZAI_SIGN_IDENTITY="My certificate"
check "a build with an identity works" build
check "signs with the named identity" logged "--options runtime --timestamp=none --sign My certificate "
check "never runs security" refuse logged "security"
unset FAZAI_SIGN_IDENTITY

FAKE_VERSION=
cd "$tmp" || exit 1
check "a build without git, into a relative folder" build --out "my apps"
app="$tmp/my apps/Fazai.app"
check "falls back to 0.0.0" plist CFBundleShortVersionString 0.0.0
check "falls back to dev" test -f "$tmp/my apps/fazai-dev-macos.zip"

before=$(/usr/bin/codesign -dvvv "$app" 2>&1 | grep '^CDHash=')
check "the app has a signature to compare" test -n "$before"
for leak in "$root/cmd" "$FAKE_MODCACHE/x"; do
  FAKE_LEAK=$leak
  check "refuses a local path in the binary" refuse build --out "my apps"
  check "names the path" said "still contains a local path"
done
FAKE_LEAK=
check "a failed build keeps the last app" test "$before" = "$(/usr/bin/codesign -dvvv "$app" 2>&1 | grep '^CDHash=')"
check "a failed build cleans up" test "$(ls -A "my apps" | wc -l)" -eq 2

FAKE_VERSION='v1 -extld=/tmp/x'
check "refuses an odd version" refuse build --out "my apps"
check "doesn't build with it" refuse logged "go "
FAKE_VERSION=v1.2.3
check "refuses an unknown argument" refuse build --install
check "refuses --out alone" refuse build --out
check "refuses an empty --out" refuse build --out ""

if [ "$failures" -gt 0 ]; then
  echo "$failures failed; output of the last build:"
  cat "$tmp/output"
  exit 1
fi
echo "ok"
