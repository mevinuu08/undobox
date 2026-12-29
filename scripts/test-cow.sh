#!/bin/bash
# Tests copy-on-write on real Btrfs and XFS filesystems (Linux, needs sudo).
# Each one lives in an image file in a new temporary folder and is removed again.
set -euo pipefail
cd "$(dirname "$0")/.."
base=$(mktemp -d)
cleanup() {
  for fs in btrfs xfs; do mountpoint -q "$base/$fs" && sudo umount "$base/$fs"; done
  rm -rf --one-file-system "$base"
}
trap cleanup EXIT
status=0
for fs in btrfs xfs; do
  truncate -s 700M "$base/$fs.img"
  "mkfs.$fs" -q "$base/$fs.img"
  mkdir "$base/$fs"
  if ! sudo mount -o loop "$base/$fs.img" "$base/$fs"; then
    echo "$fs: SKIPPED, this system cannot mount it"
    [ -z "${COW_REQUIRED:-}" ] || status=1
    continue
  fi
  sudo chown "$(id -u):$(id -g)" "$base/$fs"
  used() { sync -f "$base/$fs"; df --output=used -k "$base/$fs" | tail -1; }
  UNDOBOX_COW=1 TMPDIR="$base/$fs" go test ./internal/e2e -count=1 -run 'CopyOnWrite|RogueAgent|InterruptedUndo' || status=1

  # The space test: a 100 MB file must cost almost nothing to protect.
  go build -o "$base/undobox" ./cmd/undobox
  mkdir "$base/$fs/p"; head -c 100M /dev/urandom > "$base/$fs/p/big"
  a=$(used)
  UNDOBOX_HOME="$base/$fs/home" "$base/undobox" protect --no-background "$base/$fs/p"
  b=$(used)
  echo "$fs: protecting 100 MB used $(( (b - a) / 1024 )) MB"
  [ $((b - a)) -lt 10240 ] || status=1
  chmod -R u+w "$base/$fs/home"
done
exit $status
