# Deploying glance-lab

glance-lab has four moving parts:

| Part | What it does | Runs as | Needs |
|---|---|---|---|
| `glance-lab` | the web page (Glance fork) | you, any sandbox | its config, `extras/` |
| `glance-lab-collector` | samples the host and serves JSON on `127.0.0.1:8002` | you, read-only, sandbox optional | read access to `/proc`, `nvidia-smi`, the folders in its config |
| `tmux_feeder.sh` | writes the tmux session list and pane tails every 5 s | you, **outside** any sandbox | your tmux socket |
| `usage_snapshot.py` | writes quota percentages every 5 min | you, **outside** any sandbox | the CodexBar CLI and/or `agy`, which read your provider logins |

The feeders are split out on purpose: they are the only pieces that touch tmux or your
credentials, and they hand the collector nothing but small files in `~/.local/state/glance-lab/`.

**Recommended:** systemd user services (below). They need no root, start at boot, restart on
failure, log to the journal, and see the host exactly as you do, which is what a host
monitor wants.
**Alternative:** Docker Compose for the dashboard and collector, with the feeders still on
the host. Use it if you already run everything in containers; it needs host networking, a
`/proc` mount and the NVIDIA Container Toolkit, so it is more setup for the same result.

---

## Option A: systemd user services (recommended)

### 1. Prerequisites

- Linux with systemd. On **WSL2** add this to `/etc/wsl.conf`, then `wsl --shutdown` from Windows:
  ```ini
  [boot]
  systemd=true
  ```
- Go 1.27 or newer and Python 3.
- curl (the installer downloads the CodexBar CLI).
- Optional: `nvidia-smi` (GPU), `tmux`, the Antigravity CLI `agy`, `bwrap` (sandbox).
  Missing tools only blank the matching widget.

### 2. Install

```sh
deploy/install.sh
```

This builds both binaries (Go downloads the modules listed in `go.mod`), downloads the latest
[CodexBar](https://github.com/steipete/CodexBar) CLI release for your CPU from GitHub, checks it
against the `.sha256` file published with it, and installs:

```
~/.local/share/glance-lab/bin/        glance-lab, glance-lab-collector
~/.local/share/glance-lab/extras/     themes and fonts
~/.local/share/glance-lab/scripts/    tmux_feeder.sh, usage_snapshot.py, sandbox-collector.sh
~/.local/share/glance-lab/codexbar/   CodexBar CLI (also linked as ~/.local/bin/codexbar if that is free)
~/.config/glance-lab/                 glance.yml, collector.json, glance-lab.env   (created once, never overwritten)
~/.local/state/glance-lab/            feeder output and services edited in the page (mode 700)
~/.config/systemd/user/            glance-lab.service, glance-lab-collector.service,
                                   glance-lab-tmux.service, glance-lab-usage.service + .timer
```

and enables and starts the services. Options: `--no-codexbar` (skip the download; an existing
`codexbar` on your PATH is always used as is), `--no-start`, `--feeders`. Pin a CodexBar
version with `GLANCE_LAB_CODEXBAR_VERSION=0.84.0 deploy/install.sh`.

**Quotas.** If you had no CodexBar settings before, the installer enables the `codex`, `claude`
and `antigravity` providers (change with `GLANCE_LAB_PROVIDERS=codex,claude`). CodexBar then reads
the logins of the tools you already use; see its README for each provider. Manage them later with
`codexbar config providers` and `codexbar config enable|disable --provider <name>`. Antigravity
numbers come from `agy -p=/usage` when `agy` is installed (no model call is made).

Check the services with:

```sh
systemctl --user status 'glance-lab*'
journalctl --user -u glance-lab -u glance-lab-collector -f
```

User services stop when you log out unless lingering is on:

```sh
loginctl enable-linger "$USER"     # may ask for your password via polkit
```

### 3. Configure

| File | Reload |
|---|---|
| `~/.config/glance-lab/glance.yml` (page, widgets) | automatic on save |
| `~/.config/glance-lab/collector.json` (what to read) | `systemctl --user restart glance-lab-collector` |
| `~/.config/glance-lab/glance-lab.env` (listen address, feeder settings) | `systemctl --user restart glance-lab glance-lab-tmux` |

**Listen address.** The default `GLANCE_LAB_HOST=127.0.0.1` keeps the page on this machine.
To open it from your phone over Tailscale, set `GLANCE_LAB_HOST` to the machine's Tailscale IP
(`tailscale ip -4`). Avoid `0.0.0.0` on machines with a public address, or turn on Glance's
`auth:` first. The page shows process lists, session previews and terminal output.

**Links that work from other devices.** Service URLs such as `http://localhost:6006/` are
rewritten in the browser to the host name you opened the page with, so the same config works
on the machine itself and from a phone. The server-side health check uses the URL as written,
or `check-url:` if you set one.

**WSL.** Add `"/mnt/c"` to `disk_paths` in collector.json for a Windows `C:` meter, and set
`c-drive-warn-gb` on `lab-system`. `nvidia-smi` is found at `/usr/lib/wsl/lib/nvidia-smi`
automatically. CPU temperature is not exposed inside WSL.

### 4. Optional: sandbox the collector with bubblewrap

The collector is read-only by design. For defense in depth you can run it inside `bwrap`:
read-only system, an empty home with only the configured paths mounted read-only, its own PID
namespace (it cannot signal your processes; host `/proc` is mounted at `/hostproc`).

```sh
sudo apt install bubblewrap            # if missing
mkdir -p ~/.config/systemd/user/glance-lab-collector.service.d
cp deploy/systemd/sandbox.conf.example ~/.config/systemd/user/glance-lab-collector.service.d/sandbox.conf
systemctl --user daemon-reload && systemctl --user restart glance-lab-collector
```

`scripts/sandbox-collector.sh` derives the mounts from collector.json each time it starts, so
edit the config and restart as usual. On Ubuntu 24.04 and later, unprivileged user namespaces
are restricted by AppArmor; the distro's `bwrap` package ships a profile that allows it.

### 5. Upgrade

```sh
git pull && deploy/install.sh
```

This rebuilds glance-lab and updates CodexBar if a newer release exists. Your files in
`~/.config/glance-lab` are kept; compare them with `config/*.example.*` after an upgrade.

### 6. Remove

```sh
systemctl --user disable --now glance-lab glance-lab-collector glance-lab-tmux glance-lab-usage.timer
rm -f ~/.config/systemd/user/glance-lab*.service ~/.config/systemd/user/glance-lab*.timer
rm -rf ~/.config/systemd/user/glance-lab-collector.service.d
systemctl --user daemon-reload
rm -rf ~/.local/share/glance-lab ~/.local/state/glance-lab     # and ~/.config/glance-lab if you want
[ "$(readlink ~/.local/bin/codexbar)" = "$HOME/.local/share/glance-lab/codexbar/CodexBarCLI" ] && rm ~/.local/bin/codexbar
```

---

## Option B: Docker Compose

Linux hosts only: both containers use host networking, and the collector reads the host's
`/proc`. Docker Desktop on WSL2 needs host networking enabled (Settings → Resources → Network).

```sh
cp config/glance.example.yml config/glance.yml
cp config/collector.docker.json config/collector.json     # container paths: /data/..., /hostproc
printf 'GLANCE_LAB_UID=%s\nGLANCE_LAB_GID=%s\n' "$(id -u)" "$(id -g)" > .env
docker compose up -d --build
deploy/install.sh --feeders          # tmux and usage feeders on the host, as systemd user services
```

What the compose file does:

- builds one image with both binaries (glibc base, so the `nvidia-smi` injected by the NVIDIA
  Container Toolkit runs);
- runs both containers as your UID so they can read your session folders, the collector with a
  read-only root filesystem;
- mounts read-only: host `/proc` at `/hostproc`, `~/.local/state/glance-lab` (feeder output),
  `~/.claude/projects`, `~/.codex/sessions`, `~/.gemini/antigravity-cli/conversations`, and
  `~/runs` for training logs. Add your own log or run folders under `/data/...` and list them
  in `config/collector.json`;
- requests all GPUs with the `utility` capability. Remove that block on machines without
  NVIDIA GPUs or without the toolkit.

The disk meter in the container reports the filesystem that holds Docker's data directory
(`"/"` inside the container), usually your root disk.

Update with `git pull && docker compose up -d --build`.

---

## Running it the old way (tmux)

Before systemd units existed the author ran each part in its own tmux session with small
restart loops. That still works for quick tests:

```sh
make build
tmux new -d -s glance-lab-col 'build/glance-lab-collector -config ~/.config/glance-lab/collector.json'
tmux new -d -s glance-lab 'GLANCE_LAB_HOST=127.0.0.1 GLANCE_LAB_PORT=8000 build/glance-lab --config ~/.config/glance-lab/glance.yml'
tmux new -d -s glance-lab-feed scripts/tmux_feeder.sh   # --once for a single pass
```

but nothing restarts it after a crash or reboot, so prefer Option A for daily use.
