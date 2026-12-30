#!/usr/bin/env bash
# Builds dist/qelzar-setup-VERSION.exe on macOS or Linux.
# Needs Go, makensis (brew install makensis, or apt install nsis), curl and unzip.
#
#   ./packaging/windows/build.sh [VERSION]
set -euo pipefail

FFMPEG_VERSION=9.1
FFMPEG_SHA=b9bbbb3acece000cbeec994f856649354e52c773807841e78908374b24d658fd
WEB_VERSION=12.4
WEB_SHA=759565e5adb14be77fa2a057b2e518832090fba57d729e8b2061c1e7b6089b3a

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
version=${1:-$(sed -n 's/^version=//p' "$repo/packaging/version")}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "The version must look like 1.2.3" >&2; exit 1; }
for c in go makensis curl unzip tar; do command -v $c >/dev/null || { echo "Please install $c first" >&2; exit 1; }; done

cache=$repo/dist/cache
stage=$repo/dist/windows
rm -rf "$stage"
mkdir -p "$cache" "$stage/ffmpeg" "$stage/licenses"

sha() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }
fetch() { # url sha256 name
  local f=$cache/$3
  if [ ! -f "$f" ] || [ "$(sha "$f")" != "$2" ]; then
    echo "Fetching $3"
    curl -fSL --retry 3 --progress-bar -o "$f" "$1"
    [ "$(sha "$f")" = "$2" ] || { echo "The download of $3 is damaged" >&2; rm -f "$f"; exit 1; }
  fi
}

fetch "https://github.com/GyanD/codexffmpeg/releases/download/$FFMPEG_VERSION/ffmpeg-$FFMPEG_VERSION-essentials_build.zip" $FFMPEG_SHA "ffmpeg-$FFMPEG_VERSION.zip"
fetch "https://repo.jellyfin.org/files/server/portable/stable/v$WEB_VERSION/any/jellyfin_$WEB_VERSION.tar.xz" $WEB_SHA "jellyfin-$WEB_VERSION.tar.xz"
unzip -qjo "$cache/ffmpeg-$FFMPEG_VERSION.zip" '*/bin/ffmpeg.exe' '*/bin/ffprobe.exe' '*/LICENSE' '*/README.txt' -d "$stage/ffmpeg"
tar -xJf "$cache/jellyfin-$WEB_VERSION.tar.xz" -C "$stage" --strip-components=1 jellyfin/jellyfin-web

cat > "$stage/licenses/NOTICE.txt" <<EOF
qelzar is installed together with these separate programs:

ffmpeg $FFMPEG_VERSION, GNU General Public License 3
  Build by gyan.dev. Licence and source: see the ffmpeg folder, and
  https://github.com/GyanD/codexffmpeg/releases/tag/$FFMPEG_VERSION

Jellyfin web client $WEB_VERSION, GNU General Public License 2
  Source: https://github.com/jellyfin/jellyfin-web/tree/v$WEB_VERSION
EOF

echo "Building qelzar $version"
cd "$repo"
trap 'rm -f "$repo"/rsrc_windows_*.syso' EXIT
go run github.com/tc-hib/go-winres@v0.3.3 make --in "$here/winres.json" --arch amd64 --product-version "$version.0" --file-version "$version.0" --out rsrc
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=$version" -o "$stage/qelzar.exe" .

echo "Packing the installer"
out=$repo/dist/qelzar-setup-$version.exe
(cd "$here" && makensis -V2 -WX "-DVERSION=$version" "-DVERSION4=$version.0" "-DSOURCE=$stage" "-DSIZE_KB=$(du -sk "$stage" | cut -f1)" "-DOUT=$out" setup.nsi)
echo "Done: $out ($(($(wc -c < "$out") / 1048576)) MB)"
