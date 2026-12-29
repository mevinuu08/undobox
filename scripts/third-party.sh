#!/bin/bash
# Writes THIRD-PARTY.md: the licences of all libraries in the released programs.
set -euo pipefail
cd "$(dirname "$0")/.."
{
  echo "# Libraries used by UndoBox"
  echo
  echo "UndoBox contains the Go standard library and these libraries, under the licences below."
  for o in linux darwin windows; do
    CGO_ENABLED=1 GOOS=$o go list -e -tags desktop,production -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/... 2> /dev/null
  done | sort -u | { echo "Go $(go env GOVERSION) $(go env GOROOT)"; cat; } | while read -r path version dir; do
    [ -n "$path" ] || continue
    printf '\n## %s %s\n\n```text\n' "$path" "$version"
    find "$dir" -maxdepth 1 -type f \( -iname 'licen[cs]e*' -o -iname 'copying*' -o -iname 'notice*' \) | sort | xargs -d '\n' cat | tr -d '\r'
    printf '\n```\n'
  done
} > THIRD-PARTY.md
