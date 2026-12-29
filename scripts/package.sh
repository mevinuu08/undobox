#!/bin/bash
# Builds the app and the command for this computer into dist/.
set -euo pipefail
cd "$(dirname "$0")/.."
version=$(sed -n 's/.*Version = "\(.*\)".*/\1/p' internal/core/config.go)
os=$(go env GOOS) arch=$(go env GOARCH)
case $os in
darwin) name="undobox-$version-mac" ;; # runs on Apple and Intel chips
*) name="undobox-$version-$os-${arch/amd64/x64}" ;;
esac
rm -rf dist
mkdir -p "dist/$name"
cli() { CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$1" ./cmd/undobox; }
case $os in
linux)
  cli "dist/$name/undobox"
  go build -trimpath -tags desktop,production,webkit2_41 -ldflags "-s -w" -o "dist/$name/UndoBoxApp" ./cmd/undobox-app
  cp packaging/linux/install.sh packaging/linux/undobox.desktop cmd/undobox-app/icon.png "dist/$name/"
  cp LICENSE THIRD-PARTY.md README.md "dist/$name/"
  tar -C dist -czf "dist/$name.tar.gz" "$name"
  ;;
darwin)
  app="dist/UndoBox.app/Contents"
  mkdir -p "$app/MacOS" "$app/Resources"
  export MACOSX_DEPLOYMENT_TARGET=12.0 CGO_LDFLAGS="-framework UniformTypeIdentifiers"
  for a in arm64 amd64; do
    GOARCH=$a cli "dist/undobox-$a"
    CGO_ENABLED=1 GOARCH=$a go build -trimpath -tags desktop,production -ldflags "-s -w" -o "dist/UndoBoxApp-$a" ./cmd/undobox-app
  done
  for b in undobox UndoBoxApp; do
    lipo -create -output "$app/MacOS/$b" "dist/$b-arm64" "dist/$b-amd64"
    rm "dist/$b-arm64" "dist/$b-amd64"
  done
  sed "s/@VERSION@/$version/" packaging/macos/Info.plist > "$app/Info.plist"
  cp LICENSE THIRD-PARTY.md "$app/Resources/"
  set=dist/icon.iconset
  mkdir "$set"
  for s in 16 32 128 256; do
    sips -z $s $s cmd/undobox-app/icon.png --out "$set/icon_${s}x$s.png" > /dev/null
    sips -z $((s * 2)) $((s * 2)) cmd/undobox-app/icon.png --out "$set/icon_${s}x$s@2x.png" > /dev/null
  done
  iconutil -c icns "$set" -o "$app/Resources/icon.icns"
  rm -rf "$set" "dist/$name"
  codesign --force --deep -s - dist/UndoBox.app # a local signature; Apple has not checked this app
  ditto -c -k --keepParent dist/UndoBox.app "dist/$name.zip"
  ;;
windows)
  cli "dist/$name/undobox.exe"
  go build -trimpath -tags desktop,production -ldflags "-s -w -H windowsgui" -o "dist/$name/UndoBoxApp.exe" ./cmd/undobox-app
  cp LICENSE THIRD-PARTY.md README.md "dist/$name/"
  (cd dist && 7z a -bso0 "$name.zip" "$name")
  ;;
esac
ls -l dist
