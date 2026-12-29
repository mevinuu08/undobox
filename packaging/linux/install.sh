#!/bin/sh
# Installs UndoBox for this user only. Run with --remove to take it out again.
# Your saved copies in ~/.local/share/undobox are never touched.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
bin=$HOME/.local/bin apps=$HOME/.local/share/applications icons=$HOME/.local/share/icons/hicolor/512x512/apps
if [ "${1:-}" = --remove ]; then
  rm -f "$bin/undobox" "$bin/UndoBoxApp" "$apps/undobox.desktop" "$icons/undobox.png"
  echo "UndoBox was removed. Saved copies are still in ~/.local/share/undobox."
  exit
fi
mkdir -p "$bin" "$apps" "$icons"
install -m 755 "$here/undobox" "$here/UndoBoxApp" "$bin/"
sed "s|^Exec=.*|Exec=\"$bin/UndoBoxApp\"|" "$here/undobox.desktop" > "$apps/undobox.desktop"
install -m 644 "$here/icon.png" "$icons/undobox.png"
echo "UndoBox is installed. Open it from your app menu, or type: undobox"
case ":$PATH:" in *":$bin:"*) ;; *) echo "Note: $bin is not in your PATH, so type $bin/undobox instead." ;; esac
if ! ldconfig -p 2>/dev/null | grep -q libwebkit2gtk-4.1; then
  echo "The window needs WebKitGTK. On Ubuntu or Debian: sudo apt install libwebkit2gtk-4.1-0"
fi
