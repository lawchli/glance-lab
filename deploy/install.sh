#!/usr/bin/env bash
# Build glance-lab and install it as systemd *user* services (no root needed).
#
#   deploy/install.sh              build, install, enable and start everything
#   deploy/install.sh --feeders    only the tmux/usage feeders (when the dashboard runs in Docker)
#   deploy/install.sh --no-start   install files and units but do not enable/start them
#   deploy/install.sh --no-codexbar   do not download the CodexBar CLI
#
# Layout:
#   ~/.local/share/glance-lab/bin/{glance-lab,glance-lab-collector}   binaries
#   ~/.local/share/glance-lab/extras/                           themes and fonts
#   ~/.local/share/glance-lab/scripts/                          feeders and sandbox wrapper
#   ~/.local/share/glance-lab/codexbar/                         CodexBar CLI (pinned release, sha256-checked)
#   ~/.config/glance-lab/{glance.yml,collector.json,glance-lab.env} your config (never overwritten)
#   ~/.local/state/glance-lab/                                  feeder output read by the collector
#   ~/.config/systemd/user/glance-lab*.{service,timer}          units
set -euo pipefail
cd "$(dirname "$0")/.."
# Fixed paths: the units refer to them through %h.
SHARE=$HOME/.local/share/glance-lab
CONF=$HOME/.config/glance-lab
STATE=$HOME/.local/state/glance-lab
UNITS=$HOME/.config/systemd/user
FEEDERS_ONLY=0; START=1; CODEXBAR=1

# CodexBar CLI (MIT, https://github.com/steipete/CodexBar) is used by the usage feeder.
# It is not kept in this repository: the latest release is downloaded from GitHub at install
# time and checked against the .sha256 file published with it. Pin a version with
# GLANCE_LAB_CODEXBAR_VERSION=0.84.0 deploy/install.sh
CODEXBAR_REPO=https://github.com/steipete/CodexBar
for a in "$@"; do
  case $a in
    --feeders) FEEDERS_ONLY=1 ;;
    --no-start) START=0 ;;
    --no-codexbar) CODEXBAR=0 ;;
    -h|--help) sed -n 2,18p "$0"; exit 0 ;;
    *) echo "unknown option: $a" >&2; exit 2 ;;
  esac
done

need(){ command -v "$1" >/dev/null || { echo "missing: $1 ($2)" >&2; exit 1; }; }
need systemctl "systemd is required; on WSL enable it with [boot] systemd=true in /etc/wsl.conf"
need python3 "used by the usage feeder"
systemctl --user show-environment >/dev/null 2>&1 || { echo "systemd user manager is not running (try: loginctl enable-linger \$USER, then log in again)" >&2; exit 1; }

mkdir -p "$SHARE/bin" "$SHARE/scripts" "$CONF" "$STATE" "$UNITS"
chmod 700 "$STATE"

if [ $FEEDERS_ONLY -eq 0 ]; then
  need go "Go 1.27 or newer, https://go.dev/dl/"
  echo "building glance-lab and glance-lab-collector..."
  CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$SHARE/bin/glance-lab.new" .
  (cd collector && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$SHARE/bin/glance-lab-collector.new" .)
  mv -f "$SHARE/bin/glance-lab.new" "$SHARE/bin/glance-lab"
  mv -f "$SHARE/bin/glance-lab-collector.new" "$SHARE/bin/glance-lab-collector"
  rm -rf "$SHARE/extras"; cp -r extras "$SHARE/extras"
  [ -f "$CONF/glance.yml" ] || cp config/glance.example.yml "$CONF/glance.yml"
  [ -f "$CONF/collector.json" ] || cp config/collector.example.json "$CONF/collector.json"
fi
cp scripts/*.sh scripts/*.py "$SHARE/scripts/"; chmod +x "$SHARE/scripts/"*.sh

install_codexbar() {
  local have arch tag ver installed base tmp fresh=0
  have=$(command -v codexbar || true)
  if [ -n "$have" ] && [ "$(readlink -f "$have")" != "$(readlink -f "$SHARE/codexbar/CodexBarCLI" 2>/dev/null)" ]; then
    echo "codexbar already installed at $have; leaving it alone"
    return
  fi
  case $(uname -m) in
    x86_64|amd64) arch=x86_64 ;;
    aarch64|arm64) arch=aarch64 ;;
    *) echo "no CodexBar CLI build for $(uname -m); the quota widget will only show Codex"; return ;;
  esac
  command -v curl >/dev/null || { echo "curl missing; skipping CodexBar"; return; }
  if [ -n "${GLANCE_LAB_CODEXBAR_VERSION:-}" ]; then
    tag=v${GLANCE_LAB_CODEXBAR_VERSION#v}
  else
    # /releases/latest redirects to /releases/tag/<tag>; no API token or rate limit involved
    tag=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$CODEXBAR_REPO/releases/latest" | sed -n 's#.*/tag/##p')
    [ -n "$tag" ] || { echo "could not look up the latest CodexBar release; skipping"; return; }
  fi
  ver=${tag#v}
  installed=$("$SHARE/codexbar/CodexBarCLI" --version 2>/dev/null | grep -o '[0-9][0-9.]*' | head -1 || true)
  # No CodexBar settings yet means this is the first CodexBar on this account.
  if [ ! -e "$HOME/.codexbar" ] && [ ! -e "${XDG_CONFIG_HOME:-$HOME/.config}/codexbar" ]; then fresh=1; fi
  if [ "$installed" = "$ver" ]; then
    echo "codexbar $ver is up to date"
  else
    base=$CODEXBAR_REPO/releases/download/$tag/CodexBarCLI-$tag-linux-$arch.tar.gz
    echo "downloading CodexBar CLI $ver for $arch (about 60 MB)..."
    tmp=$(mktemp -d)
    if ! curl -fsSL -o "$tmp/codexbar.tgz" "$base" || ! curl -fsSL -o "$tmp/codexbar.tgz.sha256" "$base.sha256"; then
      echo "CodexBar download failed; skipping" >&2; rm -rf "$tmp"; return 1
    fi
    if ! (cd "$tmp" && echo "$(awk '{print $1}' codexbar.tgz.sha256)  codexbar.tgz" | sha256sum -c --quiet -); then
      echo "CodexBar checksum mismatch; not installing" >&2; rm -rf "$tmp"; return 1
    fi
    rm -rf "$SHARE/codexbar"; mkdir -p "$SHARE/codexbar"
    tar -xzf "$tmp/codexbar.tgz" -C "$SHARE/codexbar"; rm -rf "$tmp"
    echo "codexbar $ver installed to $SHARE/codexbar"
  fi
  mkdir -p "$HOME/.local/bin"
  [ -e "$HOME/.local/bin/codexbar" ] || ln -s "$SHARE/codexbar/CodexBarCLI" "$HOME/.local/bin/codexbar"
  # First CodexBar on this account only: turn on the providers the quota widget shows.
  # Change later with: codexbar config enable|disable --provider <name>
  if [ $fresh -eq 1 ]; then
    for p in $(echo "${GLANCE_LAB_PROVIDERS:-codex,claude,antigravity}" | tr ',' ' '); do
      "$SHARE/codexbar/CodexBarCLI" config enable --provider "$p" >/dev/null 2>&1 && echo "codexbar: enabled $p"
    done
  fi
}
if [ $CODEXBAR -eq 1 ]; then install_codexbar || echo "CodexBar install failed; the rest of glance-lab works without it"; fi
[ -f "$CONF/glance-lab.env" ] || cp deploy/systemd/glance-lab.env.example "$CONF/glance-lab.env"

UNIT_LIST=(glance-lab-tmux.service glance-lab-usage.service glance-lab-usage.timer)
if [ $FEEDERS_ONLY -eq 0 ]; then UNIT_LIST+=(glance-lab-collector.service glance-lab.service); fi
for u in "${UNIT_LIST[@]}"; do cp "deploy/systemd/$u" "$UNITS/$u"; done
systemctl --user daemon-reload

if [ $START -eq 1 ]; then
  ENABLE=(glance-lab-tmux.service glance-lab-usage.timer)
  if [ $FEEDERS_ONLY -eq 0 ]; then ENABLE+=(glance-lab-collector.service glance-lab.service); fi
  systemctl --user enable --now "${ENABLE[@]}"
  systemctl --user restart "${ENABLE[@]}"
  systemctl --user start glance-lab-usage.service || true   # first snapshot now; fine if codexbar/agy are absent
fi

cat <<EOF

Installed. Config: $CONF   State: $STATE
  status:  systemctl --user status 'glance-lab*'
  logs:    journalctl --user -u glance-lab -u glance-lab-collector -f
EOF
if [ $FEEDERS_ONLY -eq 0 ]; then
  # shellcheck disable=SC1091
  . "$CONF/glance-lab.env" 2>/dev/null || true
  echo "  open:    http://${GLANCE_LAB_HOST:-127.0.0.1}:${GLANCE_LAB_PORT:-8000}/"
fi
if [ "$(loginctl show-user "$USER" -p Linger --value 2>/dev/null)" != "yes" ]; then
  echo
  echo "Note: user services stop when you log out. To keep them running: loginctl enable-linger $USER"
fi
