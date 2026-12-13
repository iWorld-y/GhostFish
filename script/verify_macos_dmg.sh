#!/usr/bin/env bash
# 检查指定架构的应用包及只读挂载的 DMG 内容。
set -euo pipefail
version="$1"
arch="$2"
case "$arch" in
  arm64) macho_arch=arm64 ;;
  amd64) macho_arch=x86_64 ;;
  *) echo "不支持的 macOS 架构：$arch" >&2; exit 1 ;;
esac
app="dist/darwin-${arch}/GhostFish.app"
dmg="dist/darwin-${arch}/ghostfish-${version}-${arch}.dmg"

verify_app_bundle() {
  local bundle="$1"
  local plist="$bundle/Contents/Info.plist"
  local executable="$bundle/Contents/MacOS/GhostFish"

  test -x "$executable"
  test -s "$bundle/Contents/Resources/AppIcon.icns"
  test "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$plist")" = "io.github.iworld-y.ghostfish"
  test "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$plist")" = "$version"
  test "$(/usr/libexec/PlistBuddy -c 'Print :LSMinimumSystemVersion' "$plist")" = "13.0"
  test "$(/usr/libexec/PlistBuddy -c 'Print :LSUIElement' "$plist")" = "true"
  test "$("$executable" -version)" = "ghostfish v${version}"
  test "$(lipo -archs "$executable")" = "$macho_arch"
  codesign --verify --deep --strict --verbose=2 "$bundle"
}

verify_app_bundle "$app"
hdiutil verify "$dmg"

mount_point="$(mktemp -d)"
cleanup() {
  hdiutil detach "$mount_point" >/dev/null 2>&1 || true
  rmdir "$mount_point" 2>/dev/null || true
}
trap cleanup EXIT
hdiutil attach -nobrowse -readonly -mountpoint "$mount_point" "$dmg"
verify_app_bundle "$mount_point/GhostFish.app"
test -L "$mount_point/Applications"
test "$(readlink "$mount_point/Applications")" = "/Applications"
