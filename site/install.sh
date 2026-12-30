#!/bin/sh
# Installs or updates UndoBox on a Mac or on Linux, for you only (no password).
#   curl -fsSL https://mevinuu08.github.io/undobox/install.sh | sh
# It gets the newest version from GitHub, checks that the file is complete and
# unchanged, and puts it in place. Your saved copies and settings stay.
set -eu

main() {
  repo=https://github.com/mevinuu08/undobox/releases
  say() { printf '%s\n' "$*"; }
  die() { say "UndoBox was not installed: $*" >&2; exit 1; }
  [ "$(id -u)" != 0 ] || die "please run this as yourself, without sudo"

  tag=$(curl -fsSLI --proto '=https' -o /dev/null -w '%{url_effective}' "$repo/latest") || die "GitHub did not answer"
  version=${tag##*/v}
  case $version in *[!0-9.]* | '') die "the newest version could not be found" ;; esac
  case $(uname -s)-$(uname -m) in
    Darwin-*) name=undobox-$version-mac.zip ;;
    Linux-x86_64 | Linux-amd64) name=undobox-$version-linux-x64.tar.gz ;;
    Linux-aarch64 | Linux-arm64) name=undobox-$version-linux-arm64.tar.gz ;;
    *) die "there is no download for $(uname -s) on $(uname -m)" ;;
  esac

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  trap 'exit 1' HUP INT TERM
  say "Getting UndoBox $version..."
  for f in "$name" SHA256SUMS.txt; do
    curl -fsSL --proto '=https' --retry 3 -o "$tmp/$f" "$repo/download/v$version/$f" || die "$f could not be downloaded"
  done
  want=$(awk -v n="$name" '$2 == n || $2 == "*" n { print $1 }' "$tmp/SHA256SUMS.txt")
  got=$( (sha256sum "$tmp/$name" 2> /dev/null || shasum -a 256 "$tmp/$name") | cut -d ' ' -f 1)
  [ -n "$want" ] && [ "$want" = "$got" ] || die "the downloaded file is damaged, please try again"

  if [ "$(uname -s)" = Linux ]; then
    tar -xzf "$tmp/$name" -C "$tmp"
    "$tmp/undobox-$version-"*/install.sh
    return
  fi

  ditto -x -k "$tmp/$name" "$tmp/new"
  codesign --verify --deep --strict "$tmp/new/UndoBox.app" || die "the app is damaged, please try again"
  apps=/Applications
  [ -w "$apps" ] || apps=$HOME/Applications
  mkdir -p "$apps" "$HOME/.local/bin"
  # The old app is moved aside first, and comes back if the new one cannot be put in place.
  [ ! -e "$apps/UndoBox.app" ] || mv "$apps/UndoBox.app" "$tmp/old.app"
  if ! ditto "$tmp/new/UndoBox.app" "$apps/UndoBox.app"; then
    rm -rf "$apps/UndoBox.app"
    [ ! -e "$tmp/old.app" ] || mv "$tmp/old.app" "$apps/UndoBox.app"
    die "$apps could not be written"
  fi
  ln -sf "$apps/UndoBox.app/Contents/MacOS/undobox" "$HOME/.local/bin/undobox"
  say "UndoBox $version is installed. Open it from your Applications folder."
  case ":$PATH:" in
    *":$HOME/.local/bin:"*) ;;
    *) say "In the terminal, type ~/.local/bin/undobox" ;;
  esac
}

# Nothing runs until the whole script has arrived.
main
