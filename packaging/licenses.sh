#!/usr/bin/env bash
# Prints the licences of everything that is compiled into qelzar.
set -euo pipefail
cd "$(dirname "$0")/.."

section() { printf '\n%s\n%s\n%s\n\n' "$(printf '=%.0s' {1..78})" "$1" "$(printf '=%.0s' {1..78})"; }

echo "qelzar contains the software below. The source of each Go module is at"
echo "https://proxy.golang.org/MODULE/@v/VERSION.zip"
section "Go"
goroot=$(go env GOROOT)
cat "$goroot/LICENSE" 2>/dev/null || cat "$goroot/../LICENSE" # the latter with Homebrew
for os in linux windows; do
  GOOS=$os CGO_ENABLED=0 go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}' .
done | sort -u | while IFS='|' read -r module version dir; do
  found=0
  for f in "$dir"/*; do
    if [ -f "$f" ] && [[ $(basename "$f" | tr '[:upper:]' '[:lower:]') =~ ^(licen[sc]e|copying|notice|unlicense) ]]; then
      section "$module $version: $(basename "$f")"
      cat "$f"
      found=1
    fi
  done
  [ $found = 1 ] || { echo "$module has no licence file" >&2; exit 1; }
done
for f in internal/app/ui/vendor/*.LICENSE.txt internal/app/ui/fonts/LICENSE.txt; do
  section "Web UI: ${f#internal/app/ui/}"
  cat "$f"
done
