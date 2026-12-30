#!/usr/bin/env bash
# Installs, upgrades or removes qelzar as a systemd service on Debian, Ubuntu,
# Rocky Linux and its relatives, and WSL. In a downloaded package it installs
# the program next to it; in the repository it builds qelzar first.
#
#   sudo ./install.sh                 install or upgrade
#   sudo ./install.sh --user NAME     run the service as NAME
#   sudo ./install.sh --no-jellyfin-web
#   sudo ./install.sh --uninstall     remove, but keep the data
set -euo pipefail

GO_MIN=1.27
GO_VERSION=1.27.5
GO_SHA_amd64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
GO_SHA_arm64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb
WEB_VERSION=12.4
WEB_SHA=759565e5adb14be77fa2a057b2e518832090fba57d729e8b2061c1e7b6089b3a

LIB=/usr/local/lib/qelzar
DATA=/var/lib/qelzar
CONF=/etc/default/qelzar
UNIT=/etc/systemd/system/qelzar.service

say() { printf '\033[1m%s\033[0m\n' "$*"; }
die() { printf 'Error: %s\n' "$*" >&2; exit 1; }

run_as=${SUDO_USER:-}
web=1
remove=0
while [ $# -gt 0 ]; do
  case $1 in
    --user) run_as=${2:?--user needs a name}; shift ;;
    --no-jellyfin-web) web=0 ;;
    --uninstall) remove=1 ;;
    -h|--help) sed -n '2,11s/^# \{0,1\}//p' "$0"; exit 0 ;;
    *) die "unknown option $1" ;;
  esac
  shift
done

[ "$(uname -s)" = Linux ] || die "this script is for Linux and WSL"
[ "$(id -u)" = 0 ] || die "run it with sudo"
systemd=0
[ -d /run/systemd/system ] && systemd=1

if [ $remove = 1 ]; then
  if [ $systemd = 1 ]; then systemctl disable --now qelzar 2>/dev/null || true; fi
  rm -rf "$UNIT" "$LIB" /usr/local/bin/qelzar
  if [ $systemd = 1 ]; then systemctl daemon-reload; fi
  say "qelzar was removed. Your settings are still in $DATA and $CONF; your films were not touched."
  exit 0
fi

# The service has to write to your media folders, so it runs as you by default.
[ -n "$run_as" ] && [ "$run_as" != root ] || die "choose the account to run as: --user NAME"
id "$run_as" >/dev/null 2>&1 || die "there is no user named $run_as"
group=$(id -gn "$run_as")

here=$(cd "$(dirname "$0")" && pwd)
repo=$(dirname "$here")
ready=0
if [ -f "$here/qelzar" ]; then
  ready=1
elif [ ! -f "$repo/go.mod" ]; then
  die "the program is missing next to this script; unpack the whole package"
fi
tmp=$(mktemp -d -p /var/tmp) # on disk: /tmp is often a small part of memory
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT

need=()
for c in curl ffmpeg ffprobe tar xz; do command -v $c >/dev/null || need+=("$c"); done
# Some distributions ship an ffmpeg that cannot write H.264, which every
# conversion needs. (No pipe: grep -q would break it under pipefail.)
h264() { [[ $(ffmpeg -hide_banner -encoders 2>/dev/null || true) == *libx264* ]]; }
if [ ${#need[@]} -gt 0 ] || ! h264; then
  # shellcheck disable=SC1091
  like=$(. /etc/os-release && echo " $ID ${ID_LIKE:-} ")
  if command -v apt-get >/dev/null; then
    say "Installing ffmpeg and tools"
    apt-get update -q
    DEBIAN_FRONTEND=noninteractive apt-get install -yq curl ca-certificates ffmpeg tar xz-utils
  elif [[ $like == *" rhel "* ]] && command -v dnf >/dev/null; then
    say "Installing ffmpeg and tools (adds the EPEL and RPM Fusion repositories)"
    el=$(rpm -E %rhel)
    dnf install -yq dnf-plugins-core tar xz
    rpm -q epel-release >/dev/null || dnf install -yq epel-release ||
      dnf install -yq "https://dl.fedoraproject.org/pub/epel/epel-release-latest-$el.noarch.rpm"
    dnf config-manager --set-enabled epel
    dnf config-manager --set-enabled crb || dnf config-manager --set-enabled "codeready-builder-for-rhel-$el-$(uname -m)-rpms"
    rpm -q rpmfusion-free-release >/dev/null ||
      dnf install -yq "https://mirrors.rpmfusion.org/free/el/rpmfusion-free-release-$el.noarch.rpm"
    dnf install -yq --allowerasing ffmpeg
  else
    die "please install these first: ${need[*]:-an ffmpeg with libx264}"
  fi
  h264 || die "the installed ffmpeg cannot write H.264 (libx264)"
fi

fetch() { # url sha256 file
  curl -fSL --retry 3 --progress-bar -o "$3" "$1"
  echo "$2  $3" | sha256sum -c --quiet - || die "the download from $1 is damaged"
}

if [ $ready = 1 ]; then
  install -m 755 "$here/qelzar" "$tmp/qelzar"
  "$tmp/qelzar" -version >/dev/null 2>&1 || die "this package is not for $(uname -m) processors"
else
  go=$(command -v go || true)
  have=$([ -n "$go" ] && "$go" env GOVERSION 2>/dev/null | sed 's/^go//' || true)
  if [ -z "$have" ] || [ "$(printf '%s\n%s\n' "$GO_MIN" "$have" | sort -V | head -1)" != "$GO_MIN" ]; then
    case $(uname -m) in
      x86_64) arch=amd64 sha=$GO_SHA_amd64 ;;
      aarch64) arch=arm64 sha=$GO_SHA_arm64 ;;
      *) die "no Go download for $(uname -m); install Go $GO_MIN or newer first" ;;
    esac
    say "Fetching the Go compiler (used once, then deleted)"
    fetch "https://go.dev/dl/go$GO_VERSION.linux-$arch.tar.gz" "$sha" "$tmp/go.tgz"
    tar -xzf "$tmp/go.tgz" -C "$tmp"
    go=$tmp/go/bin/go
  fi

  say "Building qelzar"
  version=$(git -c safe.directory="$repo" -C "$repo" describe --tags --always --dirty 2>/dev/null || echo dev)
  (cd "$repo" && HOME=$tmp GOPATH=$tmp/path GOCACHE=$tmp/cache GOTOOLCHAIN=local CGO_ENABLED=0 \
    "$go" build -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$version" -o "$tmp/qelzar" .)
fi

if [ $web = 1 ] && [ "$(cat "$LIB/jellyfin-web/.version" 2>/dev/null)" != "$WEB_VERSION" ]; then
  say "Fetching the official Jellyfin web client $WEB_VERSION"
  fetch "https://repo.jellyfin.org/files/server/portable/stable/v$WEB_VERSION/any/jellyfin_$WEB_VERSION.tar.xz" "$WEB_SHA" "$tmp/jf.tar.xz"
  mkdir -p "$LIB" "$tmp/jf"
  tar -xJf "$tmp/jf.tar.xz" -C "$tmp/jf" jellyfin/jellyfin-web
  echo "$WEB_VERSION" > "$tmp/jf/jellyfin/jellyfin-web/.version"
  rm -rf "$LIB/jellyfin-web"
  mv "$tmp/jf/jellyfin/jellyfin-web" "$LIB/jellyfin-web"
  chown -R root:root "$LIB"
  chmod -R u=rwX,go=rX "$LIB"
fi

install -m 755 "$tmp/qelzar" /usr/local/bin/qelzar
if command -v restorecon >/dev/null; then # SELinux labels
  restorecon -R /usr/local/bin/qelzar "$LIB" 2>/dev/null || true
fi
install -d -m 750 -o "$run_as" -g "$group" "$DATA"
if [ -n "$(find "$DATA" -maxdepth 1 -name qelzar.db ! -user "$run_as")" ]; then chown -R "$run_as:$group" "$DATA"; fi

if [ ! -f "$CONF" ]; then
  cat > "$CONF" <<EOF
# Settings for the qelzar service. Afterwards: sudo systemctl restart qelzar
QELZAR_PORT=8096
# QELZAR_BIND=127.0.0.1
# A folder with changed copies of files from internal/app/ui:
# QELZAR_UI=/home/$run_as/qelzar-ui
EOF
fi
webline=
[ -d "$LIB/jellyfin-web" ] && [ $web = 1 ] && webline="Environment=QELZAR_JELLYFIN_WEB=$LIB/jellyfin-web"
cat > "$UNIT" <<EOF
[Unit]
Description=qelzar media server
Wants=network-online.target
After=network-online.target

[Service]
User=$run_as
Group=$group
Environment=QELZAR_DATA=$DATA
$webline
EnvironmentFile=-$CONF
ExecStart=/usr/local/bin/qelzar
Restart=always
RestartSec=3
TimeoutStopSec=30
LimitNOFILE=65536
NoNewPrivileges=yes
ProtectSystem=full
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes

[Install]
WantedBy=multi-user.target
EOF

port=$(sed -n 's/^QELZAR_PORT=//p' "$CONF" | tail -1)
port=${port:-8096}
wsl=0
grep -qi microsoft /proc/sys/kernel/osrelease && wsl=1
if [ $systemd = 0 ]; then
  say "qelzar is installed, but systemd is not running, so it was not started."
  if [ $wsl = 1 ]; then
    printf 'Add these two lines to /etc/wsl.conf, then run "wsl --shutdown" in Windows and start WSL again:\n\n[boot]\nsystemd=true\n\nAfterwards: sudo systemctl enable --now qelzar\n'
  else
    printf 'Start it yourself with: QELZAR_DATA=%s qelzar\n' "$DATA"
  fi
  exit 0
fi

systemctl daemon-reload
systemctl enable --quiet qelzar
systemctl restart qelzar
for _ in $(seq 50); do
  if curl -fs -o /dev/null "http://127.0.0.1:$port/System/Ping"; then
    say "qelzar is running. Open http://localhost:$port to set it up."
    [ $wsl = 1 ] || printf 'From other devices: http://%s:%s\n' "$(hostname -I | awk '{print $1}')" "$port"
    [ $wsl = 1 ] && printf 'To reach it from your TV or phone, see "WSL and other devices" at https://github.com/vasha-dev/qelzar.\n'
    if systemctl is-active -q firewalld; then
      printf 'The firewall blocks other devices. To let them in:\n  sudo firewall-cmd --permanent --add-port=%s/tcp --add-port=7359/udp && sudo firewall-cmd --reload\n' "$port"
    fi
    exit 0
  fi
  sleep 0.2
done
journalctl -u qelzar -n 20 --no-pager >&2 || true
die "qelzar did not start; see the messages above"
