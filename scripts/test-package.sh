#!/bin/bash
# Unpacks a finished download into an empty folder and uses it as a person would:
# protect a folder, let an "agent" wreck it, undo, compare, open the window.
# Usage: scripts/test-package.sh FILE. Needs a display (on Linux: xvfb-run).
set -euo pipefail
cd "$(dirname "$0")/.."
version=$(sed -n 's/.*Version = "\(.*\)".*/\1/p' internal/core/config.go)
pack=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
tmp=$(mktemp -d)
app=
stop() { [ -z "$app" ] || kill "$app" 2> /dev/null || true; }
trap stop EXIT
cd "$tmp"
export UNDOBOX_HOME="$tmp/saved"
[ "${OS:-}" != Windows_NT ] || UNDOBOX_HOME=$(cygpath -w "$UNDOBOX_HOME")
case $pack in
*.tar.gz)
  tar xzf "$pack"
  export HOME="$tmp/home" # install.sh only writes there
  mkdir "$HOME"
  ./undobox-*/install.sh
  dir=$HOME/.local/bin cli=$dir/undobox
  ;;
*mac*)
  ditto -x -k "$pack" .
  codesign --verify --deep --strict UndoBox.app
  dir=UndoBox.app/Contents/MacOS cli=$PWD/$dir/undobox
  for b in "$cli" "$dir/UndoBoxApp"; do lipo "$b" -verify_arch arm64 x86_64; done
  ;;
*)
  7z x -bso0 "$pack"
  dir=$(echo undobox-*) cli=$PWD/$dir/undobox.exe
  ;;
esac
test "$("$cli" version | tr -d '\r')" = "UndoBox $version"

mkdir -p work/photos work/.hidden
for i in 1 2 3 4 5; do head -c 50000 /dev/urandom > "work/photos/$i.jpg"; done
head -c 3000000 /dev/urandom > work/big.bin
echo "KEY=1" > work/.env
echo "notes" > "work/.hidden/my notes.txt"
cp -R work before
cd work
"$cli" protect --no-background
"$cli" run -- bash -c 'rm -rf photos .hidden .env; echo broken > big.bin; echo new > extra.txt'
test ! -e photos
"$cli" undo --yes
cd ..
diff -r before work
echo "Everything came back."

"$dir/UndoBoxApp" &
app=$!
sleep 12
kill -0 "$app"
echo "The window opened and stayed open."
