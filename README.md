# qelzar

A media server for Windows, Linux and WSL with a built-in downloader. Request a
film or series, and qelzar searches your sites, picks a release, downloads it and
files it in your library. Watch in the browser or in any Jellyfin app.

One program, no database server, no separate torrent client. It speaks the
Jellyfin 12.4 API but contains no Jellyfin code.

Only download what you have the right to.

## Install

### Windows

Download `qelzar-setup-VERSION.exe` from the
[latest release](https://github.com/vasha-dev/qelzar/releases/latest) and run it
on 64-bit Windows 10 or 11 (on an ARM PC: 11). It needs no administrator, and
brings ffmpeg and the official Jellyfin web client with it. Your browser then
opens for the setup.

- The installer is not signed, so Windows may say it protected your PC. Choose
  **More info**, then **Run anyway**. If Smart App Control blocks it instead,
  that has to be turned off first (**Windows Security, App & browser control**);
  Windows makes no exceptions for single programs.
- When Windows asks about network access, allow it. Otherwise your TV and phone
  cannot reach qelzar.

qelzar has an icon next to the clock, perhaps behind the **^** arrow. Its menu
opens qelzar, shows the log, decides whether it starts with Windows, and quits
it. While something is downloading or playing, the PC does not go to sleep. To
upgrade, run a newer installer; to remove it, use **Installed apps** in the
Windows settings.

Settings and unfinished downloads are in `%LOCALAPPDATA%\qelzar`. To back up,
quit qelzar and copy `qelzar.db*` from there.

To build the installer, on macOS or Linux with Go and NSIS:

```sh
./packaging/windows/build.sh    # writes dist/qelzar-setup-VERSION.exe
```

### Linux and WSL

On Debian, Ubuntu, Rocky Linux (or AlmaLinux, RHEL) or WSL:

```sh
curl -fL https://github.com/vasha-dev/qelzar/releases/latest/download/qelzar-linux-$(uname -m).tar.gz | tar xz
sudo ./qelzar-linux/install.sh
```

Then open <http://localhost:8096>. Setup asks for an account and a folder for
your films; after that, add at least one site.

The script installs ffmpeg and qelzar, fetches the official Jellyfin web client
and starts a service that runs as you, so it can write to your media folders. To
upgrade, run both commands again. `--uninstall` removes everything except your
data in `/var/lib/qelzar`.

To install from source instead, clone this repository and run
`sudo ./packaging/install.sh`; it fetches a Go compiler if there is none.
`./packaging/linux/build.sh` builds the packages.

On Rocky and its relatives, ffmpeg comes from RPM Fusion; the script adds that
repository and EPEL.

| | |
|---|---|
| Logs | `journalctl -u qelzar -f` |
| Port and other options | `/etc/default/qelzar`, then `sudo systemctl restart qelzar` |
| Backup | stop the service, then copy `/var/lib/qelzar/qelzar.db*` |

#### WSL and other devices

WSL needs systemd: put `systemd=true` under `[boot]` in `/etc/wsl.conf`, then run
`wsl --shutdown` in Windows.

By default only the Windows PC itself can reach programs in WSL. For your TV or
phone, on Windows 11, put this in `C:\Users\YOU\.wslconfig` and run
`wsl --shutdown`:

```ini
[wsl2]
networkingMode=mirrored
```

and allow the port in an administrator PowerShell:

```powershell
New-NetFirewallHyperVRule -Name qelzar -DisplayName qelzar -Direction Inbound -VMCreatorId '{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}' -Protocol TCP -LocalPorts 8096
```

Windows drives are under `/mnt`, such as `/mnt/d/Films`.

### Good to know

While a download is being shared it exists twice if the library is on another
drive than qelzar's own data; the sharing limits are under **Settings,
Downloads**.

Do not expose the port to the internet directly. Use a VPN such as Tailscale or
WireGuard, or a reverse proxy with HTTPS.

## Sites

Each site is described by a YAML file in the Cardigann format that Prowlarr and
Jackett use, so nearly all their definitions can be added as they are: **Settings,
Sites, Add a site**. **Test** shows what a site returns. The Internet Archive is
included; [its definition](internal/sites/builtin/internetarchive.yml) is a good
starting point for your own.

Supported: HTML, JSON and XML sites, with form, cookie and simple logins. Not
supported: captchas, and sites behind a Cloudflare browser check.

## How a release is picked

The title, year, season and episode must match. Cinema recordings, 3D, trailers
and anything over your size limit are ruled out. Among the rest, the resolution
you prefer counts most, then the number of seeders and the source. A release
that stalls, contains no video or does not play is dropped, and the next best is
tried. If nothing fits, qelzar looks again later, at growing intervals of up to
12 hours. Series are followed: new episodes are fetched after they air.

Without a TMDB key, series details come from TVmaze and film details from
Wikipedia. A free [TMDB](https://www.themoviedb.org/settings/api) key gives
better matches and artwork.

## Jellyfin apps

Enter the server address in the app and sign in with your qelzar account, or use
Quick Connect (**Settings, Users**). The official web client is at `/web/`; some
apps show that one.

Not implemented: music, books, photos, live TV, SyncPlay, plugins, trickplay
images, and several versions of one film as a single entry.

## Changing the look

The UI is plain HTML, CSS and JavaScript in [internal/app/ui](internal/app/ui),
without a build step.

| | |
|---|---|
| Colours, font, sizes | `css/theme.css` |
| Layout | `css/app.css`, and `css/player.css` for the video player |
| Frame: menu, search, account | `js/app.js` |
| Pages | `js/pages/` |

To try changes without rebuilding, point `QELZAR_UI` at a folder and reload the
page. It only needs the files that differ from the built-in ones.

## Development

Needs Go 1.27 and ffmpeg.

```sh
go run . -data ./data -ui internal/app/ui
go test ./...
```

| | |
|---|---|
| `internal/jellyfin` | Jellyfin API, playback decisions, HLS conversion |
| `internal/library` | scanner, ffprobe, metadata |
| `internal/sites` | site definitions and searching |
| `internal/downloads` | requests, picking, torrents, import |
| `internal/app` | qelzar's own API and web UI |

Includes [hls.js](https://github.com/video-dev/hls.js) (Apache 2.0),
[Lucide](https://lucide.dev) icons (ISC) and the
[Onest](https://github.com/googlefonts/onest) font (OFL).