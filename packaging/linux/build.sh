#!/usr/bin/env bash
# Builds the packages for Linux and WSL on macOS or Linux. Needs only Go.
#
#   ./packaging/linux/build.sh [VERSION]    writes dist/qelzar-linux-*.tar.gz
set -euo pipefail

repo=$(cd "$(dirname "$0")/../.." && pwd)
version=${1:-$(sed -n 's/^version=//p' "$repo/packaging/version")}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "The version must look like 1.2.3" >&2; exit 1; }

if tar --version | grep -q bsdtar; then
  owner=(--uid 0 --gid 0 --uname root --gname root --no-xattrs --no-mac-metadata)
else
  owner=(--owner=root:0 --group=root:0)
fi
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$repo/dist" "$stage/qelzar-linux"
cd "$repo"
packaging/licenses.sh > "$stage/qelzar-linux/LICENSES.txt"
install -m 755 packaging/install.sh "$stage/qelzar-linux/install.sh"

# Named like the output of "uname -m", so that one download command fits all.
for target in amd64:x86_64 arm64:aarch64; do
  echo "Building qelzar $version for ${target#*:}"
  GOOS=linux GOARCH=${target%:*} CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$stage/qelzar-linux/qelzar" .
  out=$repo/dist/qelzar-linux-${target#*:}.tar.gz
  tar -czf "$out" "${owner[@]}" -C "$stage" qelzar-linux
  echo "Done: $out ($(($(wc -c < "$out") / 1048576)) MB)"
done
