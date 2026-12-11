#!/bin/sh
set -eu
DEFAULT_SERVER_URL="__AGENTLOG_DEFAULT_SERVER__"
server=$DEFAULT_SERVER_URL code= version=latest insecure=0 backfill=1 timer=1 install_dir="$HOME/.local/bin"
while [ "$#" -gt 0 ]; do
  case $1 in
    --server|--code|--version|--install-dir) [ "$#" -ge 2 ] || { echo "Missing value for $1" >&2; exit 1; }; opt=$1; shift; case $opt in --server) server=$1;; --code) code=$1;; --version) version=$1;; --install-dir) install_dir=$1;; esac;;
    --allow-insecure) insecure=1;; --no-backfill) backfill=0;; --no-timer) timer=0;;
    -*) echo "Unknown option: $1" >&2; exit 1;;
    *) [ -z "$code" ] || { echo 'Unexpected positional argument' >&2; exit 1; }; code=$1;;
  esac
  shift
done
[ "$server" != "__AGENTLOG_DEFAULT_""SERVER__" ] || server=
if [ -n "$code" ]; then
  case $code in ??????) case $code in *[!0-9]*) echo 'Code must contain six digits' >&2; exit 1;; esac;; *) echo 'Code must contain six digits' >&2; exit 1;; esac
  [ -n "$server" ] || { echo 'Specify --server with --code' >&2; exit 1; }
fi
case $(uname -s) in Linux) os=linux;; Darwin) os=darwin;; *) echo 'Unsupported OS' >&2; exit 1;; esac
case $(uname -m) in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) echo 'Unsupported architecture' >&2; exit 1;; esac
case $version in latest) endpoint=latest;; v[0-9]*) case $version in *[!a-zA-Z0-9._-]*) echo 'Invalid version' >&2; exit 1;; esac; endpoint="tags/$version";; *) echo 'Version must be latest or a v-prefixed tag' >&2; exit 1;; esac
tmp=$(mktemp -d "${TMPDIR:-/tmp}/agentlog.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
curl -fsSL "https://api.github.com/repos/Cybecho/agentlog/releases/$endpoint" -o "$tmp/release.json"
tag=$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$tmp/release.json" | head -n 1)
case $tag in v[0-9]*) case $tag in *[!a-zA-Z0-9._-]*) echo 'Invalid release tag' >&2; exit 1;; esac;; *) echo 'Could not determine release tag' >&2; exit 1;; esac
[ "$version" = latest ] || [ "$tag" = "$version" ] || { echo 'Unexpected release tag' >&2; exit 1; }
archive="agentlog_${tag#v}_${os}_${arch}.tar.gz"
base="https://github.com/Cybecho/agentlog/releases/download/$tag"
curl -fsSL "$base/$archive" -o "$tmp/$archive"
curl -fsSL "$base/checksums.txt" -o "$tmp/checksums.txt"
expected=$(awk -v f="$archive" '$2 == f || $2 == "*" f {print $1}' "$tmp/checksums.txt")
[ "$(printf '%s' "$expected" | wc -c | tr -d ' ')" -eq 64 ] || { echo 'Missing or ambiguous checksum' >&2; exit 1; }
if command -v sha256sum >/dev/null 2>&1; then actual=$(sha256sum "$tmp/$archive" | awk '{print $1}'); elif command -v shasum >/dev/null 2>&1; then actual=$(shasum -a 256 "$tmp/$archive" | awk '{print $1}'); else echo 'sha256sum or shasum is required' >&2; exit 1; fi
[ "$actual" = "$expected" ] || { echo 'Checksum mismatch' >&2; exit 1; }
tar -xzf "$tmp/$archive" -C "$tmp" agentlog
mkdir -p "$install_dir"
install_dir=$(cd "$install_dir" && pwd -P)
install -m 755 "$tmp/agentlog" "$install_dir/agentlog"
bin="$install_dir/agentlog"
if [ "$os" = darwin ] && command -v codesign >/dev/null 2>&1; then
  codesign -s - --force "$bin" >/dev/null 2>&1 || :
fi
case :$PATH: in *:"$install_dir":*) :;; *) echo "Add $install_dir to your PATH.";; esac
if [ -n "$code" ]; then
  pair_rc=0
  if [ "$insecure" -eq 1 ]; then
    "$bin" pair "$server" "$code" --allow-insecure 2>"$tmp/pair.err" || pair_rc=$?
  else
    "$bin" pair "$server" "$code" 2>"$tmp/pair.err" || pair_rc=$?
  fi
  if [ "$pair_rc" -ne 0 ]; then
    cat "$tmp/pair.err" >&2
    if [ "$os" = darwin ] && grep -qi "no route to host" "$tmp/pair.err"; then
      cat >&2 <<'MAC_HINT'

macOS blocked LAN access ("no route to host") due to Local Network Privacy:
  1. Open System Settings -> Privacy & Security -> Local Network and enable your terminal app.
  2. Run from a local macOS terminal (not a remote SSH session), or connect via Tailscale/HTTPS domain.
  3. Issue a fresh 6-digit pairing code in the Web UI and retry.
MAC_HINT
    fi
    exit "$pair_rc"
  fi
  if [ "$backfill" -eq 1 ]; then
    "$bin" scan --once --full
  else
    "$bin" doctor
  fi
  if [ "$timer" -eq 1 ]; then
    if [ "$os" = linux ]; then
      if command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
        dir="$HOME/.config/systemd/user"; mkdir -p "$dir"
        # systemd requires quoted paths and escaped percent specifiers.
        escaped=$(printf '%s' "$bin" | sed 's/\\/\\\\/g; s/"/\\"/g; s/%/%%/g')
        printf '[Unit]\nDescription=AgentLog scan\n[Service]\nType=oneshot\nExecStart="%s" scan --once\n' "$escaped" > "$dir/agentlog-scan.service"
        printf '[Unit]\nDescription=AgentLog scan every five minutes\n[Timer]\nOnBootSec=1min\nOnUnitActiveSec=5min\nPersistent=true\n[Install]\nWantedBy=timers.target\n' > "$dir/agentlog-scan.timer"
        systemctl --user daemon-reload && systemctl --user enable --now agentlog-scan.timer
      else echo "systemd user service unavailable; configure cron to run $bin scan --once every 5 minutes."; fi
    else
      dir="$HOME/Library/LaunchAgents"; mkdir -p "$dir"; plist="$dir/io.agentlog.scan.plist"
      escaped=$(printf '%s' "$bin" | sed 's/\&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g; s/"/\&quot;/g; s/'"'"'/\&apos;/g')
      printf '%s\n' '<?xml version="1.0" encoding="UTF-8"?>' '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">' '<plist version="1.0"><dict>' '<key>Label</key><string>io.agentlog.scan</string>' "<key>ProgramArguments</key><array><string>$escaped</string><string>scan</string><string>--once</string></array>" '<key>StartInterval</key><integer>300</integer><key>RunAtLoad</key><true/>' '</dict></plist>' > "$plist"
      launchctl bootout "gui/$(id -u)/io.agentlog.scan" >/dev/null 2>&1 || :
      launchctl bootstrap "gui/$(id -u)" "$plist"
    fi
  fi
fi
echo "Installed $bin"
