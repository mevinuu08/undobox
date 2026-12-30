#!/bin/bash
# Installs UndoBox with the line from the website, uses it, and installs it again
# over a running one. It changes the computer, so it only runs on a CI machine.
set -euo pipefail
[ "${CI:-}" = true ] || { echo "This only runs on a CI machine."; exit 1; }
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
ok() { echo "ok: $*"; }
case "${OS:-$(uname -s)}" in
Windows_NT)
  export MSYS2_ARG_CONV_EXCL='*'
  dir=$(cygpath "$LOCALAPPDATA")/Programs/UndoBox cli=$dir/undobox.exe app=$dir/UndoBoxApp.exe
  # Both the PowerShell that comes with Windows and the newer one.
  shells=(powershell pwsh) turn=0
  install() { "${shells[turn++ % 2]}" -NoProfile -ExecutionPolicy Bypass -Command 'Get-Content -Raw site/install.ps1 | iex; undobox version'; }
  ;;
Darwin) install() { sh < site/install.sh; }; cli=$HOME/.local/bin/undobox app=/Applications/UndoBox.app/Contents/MacOS/UndoBoxApp ;;
*) install() { sh < site/install.sh; }; cli=$HOME/.local/bin/undobox app=$HOME/.local/bin/UndoBoxApp ;;
esac

install | tee "$tmp/out"; grep -q "is installed" "$tmp/out"; ok "installed"
version=$("$cli" version | tr -d '\r')
[ "$version" = "UndoBox $(sed -n 's/.*Version = "\(.*\)".*/\1/p' internal/core/config.go)" ] || echo "note: installed $version"
mkdir -p "$tmp/work/photos"; for i in 1 2 3; do head -c 50000 /dev/urandom > "$tmp/work/photos/$i.jpg"; done
cp -R "$tmp/work" "$tmp/before"
cd "$tmp/work"
"$cli" protect; "$cli" login on; ok "protected, with the background check running"
"$cli" run -- bash -c 'rm -rf photos'
cd - > /dev/null

install | tee "$tmp/out"; grep -q "is installed" "$tmp/out"; ok "installed again while it was running"
test "$("$cli" version | tr -d '\r')" = "$version"
(cd "$tmp/work" && "$cli" undo --yes); diff -r "$tmp/before" "$tmp/work"; ok "the history is still there, and undo works"
"$cli" status
if [ "${OS:-}" = Windows_NT ]; then
  test -e "$(cygpath "$APPDATA")/Microsoft/Windows/Start Menu/Programs/UndoBox.lnk"
  powershell -NoProfile -Command '$p=[string](Get-Item HKCU:\Environment).GetValue("Path","","DoNotExpandEnvironmentNames"); $n=@($p -split ";" | ? {$_ -like "*UndoBox"}).Count; "PATH: $p"; if ($n -ne 1) {exit 1}'
  ok "Start menu entry, and once in the PATH"
fi
"$app" & sleep 10; kill -0 $!; ok "the window opens"

# A damaged download must change nothing.
if [ "${OS:-}" != Windows_NT ]; then
  mkdir "$tmp/bin"; real=$(command -v curl)
  printf '#!/bin/sh\n%s "$@" || exit\nfor a in "$@"; do case $a in *undobox-*.zip|*undobox-*.tar.gz) [ -f "$a" ] && echo x >> "$a";; esac; done; true\n' "$real" > "$tmp/bin/curl"; chmod +x "$tmp/bin/curl"
  if PATH="$tmp/bin:$PATH" sh < site/install.sh > "$tmp/out" 2>&1; then cat "$tmp/out"; echo "a damaged file was installed"; exit 1; fi
  grep -q damaged "$tmp/out"; test "$("$cli" version)" = "$version"; ok "a damaged download is refused"
fi
