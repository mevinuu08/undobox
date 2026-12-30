#!/bin/bash
# Uses the real window with a real mouse on Windows and Mac, as a person would.
# It changes settings of the computer, so it only runs on a throwaway CI machine.
# Usage: scripts/test-window.sh DOWNLOAD PICTURES
set -Eeuo pipefail
[ "${CI:-}" = true ] || { echo "This only runs on a CI machine."; exit 1; }
here=$(cd "$(dirname "$0")/window" && pwd)
mkdir -p "$2"; pics=$(cd "$2" && pwd)
tmp=$(mktemp -d)
# Put the program where a person would.
case $1 in
*windows*) dir=$(cygpath "$LOCALAPPDATA")/Programs/UndoBox; 7z x -bso0 -o"$(cygpath -w "$tmp/new")" "$1"; mkdir -p "${dir%/*}"; mv "$tmp"/new/undobox-* "$dir" ;;
*mac*) dir=/Applications/UndoBox.app/Contents/MacOS; ditto -x -k "$1" /Applications ;;
*) echo "no window test for $1"; exit 1 ;;
esac
if [ "${OS:-}" = Windows_NT ]; then
  fw=/c/Windows/Microsoft.NET/Framework64/v4.0.30319
  (cd "$tmp" && MSYS2_ARG_CONV_EXCL='*' $fw/csc.exe -nologo -platform:x64 -out:hand.exe -r:"$(cygpath -w $fw/WPF/UIAutomationClient.dll)" -r:"$(cygpath -w $fw/WPF/UIAutomationTypes.dll)" -r:"$(cygpath -w $fw/WPF/WindowsBase.dll)" -r:System.Drawing.dll -r:System.Windows.Forms.dll "$(cygpath -w "$here/hand.cs")")
  hand=$tmp/hand.exe cli=$dir/undobox.exe work=$(cygpath "$USERPROFILE")/Documents/garden-website
  shot() { "$hand" shot "$(cygpath -w "$pics/$1.png")"; }
  native() { cygpath -w "$1"; }
  open_app() { "$dir/UndoBoxApp.exe" & }
  open_again() { h run "$(cygpath -w "$dir/UndoBoxApp.exe")"; }
  login_on() { reg query 'HKCU\Software\Microsoft\Windows\CurrentVersion\Run' -v UndoBox > /dev/null 2>&1; }
  dark() { reg add 'HKCU\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize' -v AppsUseLightTheme -t REG_DWORD -d 0 -f > /dev/null; }
  picker="Select Folder"
  export MSYS2_ARG_CONV_EXCL='*'
else
  swiftc -O -o "$tmp/hand" "$here/hand.swift"
  hand=$tmp/hand cli=$dir/undobox work=$HOME/Documents/garden-website
  shot() { screencapture -x "$pics/$1.png"; }
  native() { echo "$1"; }
  open_app() { open "${dir%/Contents/MacOS}"; }
  open_again() { open_app; }
  login_on() { test -e "$HOME/Library/LaunchAgents/io.undobox.guard.plist"; }
  dark() { osascript -e 'tell app "System Events" to tell appearance preferences to set dark mode to true'; }
  picker=Open
fi
h() { "$hand" "$@"; }
failed() { echo "FAILED at line $1"; shot failed || true; h tree > "$pics/failed.txt" 2>&1 || true; }
trap 'failed $LINENO' ERR
not() { if "$@"; then return 1; fi; } # with set -e, a plain ! would never fail
ok() { echo "ok: $*"; }

mkdir -p "$work/photos" "$work/späte Blüte"
for i in 1 2 3 4 5; do head -c 90000 /dev/urandom > "$work/photos/$i.jpg"; done
echo "KEY=1" > "$work/.env"
echo "<h1>Garden</h1>" > "$work/index.html"
echo "buy seeds" > "$work/notes.md"
echo "写真" > "$work/späte Blüte/写真.txt"
cp -R "$work" "$tmp/before"

# A new Windows 11 machine first asks about privacy, on top of everything, and
# wants to update its Linux part in a window that takes the keyboard.
quiet() { [ "${OS:-}" != Windows_NT ] || for p in WWAHost wsl; do taskkill /f /im $p.exe > /dev/null 2>&1 || true; done; }
quiet

open_app
h wait "An undo button for AI agents" 40; shot 01-start; ok "the window opens"
h click "Protect a folder…"; sleep 1; shot 02-picker
quiet; h folder "$(native "$work")"; shot 03-picked
h click "$picker"
h wait "Keep it protected after a restart?*" 40; shot 04-ask
h click "Start when I log in"
h wait "Protected: 9 files*"; h wait "Background check is on"; shot 05-protected
login_on; ok "protected, and set to start at login"

(cd "$work" && "$cli" run -- bash -c 'rm -rf photos .env "späte Blüte"; echo broken > index.html; echo agent >> notes.md')
echo "call Anna" >> "$work/notes.md"
h wait "You or another program" 60; shot 06-changes; ok "the changes show up"
h click "Undo…"; h wait "Go back to before*"; shot 07-preview
h click "Maybe your own edits*"; sleep 1; shot 08-own
h click "Undo * items"; h wait "Done" 40; shot 09-done
h click "Close"
grep -q "call Anna" "$work/notes.md"
cp "$work/notes.md" "$tmp/before/notes.md"; diff -r "$tmp/before" "$work"; ok "undo brought everything back and kept the own edit"

h click "Background check is on"; h wait "Settings"; shot 10-settings
h click "Save before every Claude Code step*"; sleep 2; grep -q undobox ~/.claude/settings.json; ok "Claude Code setting on"
h click "Save before every Claude Code step*"; sleep 2; not grep -q undobox ~/.claude/settings.json; ok "and off"
h click "Start when I log in*"; sleep 2; not login_on; ok "start at login off"
h click "Save in the background*"; sleep 3; h click "Done"
h wait "Not being watched*"; shot 11-off; ok "background check off, and it says so"
h click "Background check is off"; h click "Save in the background*"; sleep 2; h click "Done"
h wait "Protected: *"; ok "and on again"

h click "*garden-website" ; sleep 4; shot 12-folder
quiet; open_again; sleep 4; shot 13-second; h front; ok "opening it again brings it to the front"
h click "Stop protecting"; h wait "Stop protecting this folder?*"; shot 14-stop
h click "Delete saved copies"; h wait "An undo button for AI agents"; ok "stopped protecting"
diff -r "$tmp/before" "$work"
quiet; open_again; sleep 3; h close; sleep 4; h tree > "$tmp/t"; not grep -q "undo button" "$tmp/t"; ok "the window closes"
dark; open_again; h wait "An undo button for AI agents"; sleep 1; shot 15-dark; ok "dark"
