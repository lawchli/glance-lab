# glance-lab

**A self-hosted dashboard for one ML workstation and the AI coding agents running on it.**
GPU, CPU, memory and disks; Claude Code, Codex and Antigravity sessions and their quotas;
tmux panes and log tails; TensorBoard / JSONL / MLflow training curves; and links to the
other web tools on the box. One page, readable on a phone, about 30 MB of RAM.

glance-lab is a fork of [Glance](https://github.com/glanceapp/glance) with a set of `lab-*`
widgets and a small read-only collector service. Everything Glance can do still works.

> **Status:** early, built for one WSL2 + RTX laptop and now being cleaned up for others.
> The widget UI text is currently Simplified Chinese; config keys and docs are English.
> 中文简介见 [README.zh-CN.md](README.zh-CN.md)。

<!-- Screenshots: add docs/glance-lab/screenshots/desktop.png and phone.png, then uncomment.
<p align="center">
  <img src="docs/glance-lab/screenshots/desktop.png" width="70%" alt="glance-lab on a desktop browser">
  <img src="docs/glance-lab/screenshots/phone.png" width="24%" alt="glance-lab on a phone">
</p>
-->

## What it shows

| Widget | Shows |
|---|---|
| `lab-gpu` | Per-GPU cards: utilization, VRAM with a limit line, power, temperature, clocks, history |
| `lab-cpu`, `lab-memory`, `lab-disks` (or all in one `lab-system`) | CPU total, per-core heatmap and load; memory; disks (WSL's `C:` gets its own meter) |
| `lab-agents` | Running Claude Code / Codex / Antigravity processes, recent sessions with subagents folded, last few events |
| `lab-usage` | Quota windows, resets and pace for Claude Code, Codex and Antigravity (via [CodexBar](https://github.com/steipete/CodexBar) and `agy /usage`) |
| `lab-tmux` | tmux sessions with every window and pane, the command running in each, and its recent output |
| `lab-live` | Tails of chosen tmux panes and log files, with detected progress (`step 3/10`, `42%`) |
| `lab-training` | Training curves from TensorBoard, Weights & Biases (local `.wandb` files, no login), MLflow and `metrics.jsonl`/CSV, with EMA smoothing; pick run and tag in the widget |
| `lab-tensorboard` | TensorBoard link, up/down state and recent runs |
| `lab-services` | Cards for your other web tools, grouped, with health checks; add and edit them in the page; optional tools show "not running" instead of an error |
| `lab-docker` | Docker container states, CPU/memory stats, on-demand log tails, and guarded start/stop/restart/pause controls (read-only unless `allow-actions: true`) |
| `lab-metric` | Any single metric above as a small card |

In the page, each viewer can:

- filter by section (hardware, sessions, services, lab) from the header, and switch between a
  2- and 3-column grid; drag, hide or collapse widgets (touch works, long-press to drag);
- draw each metric as btop-style block bars, a line chart, a ring gauge or plain text, with a
  5-minute to 1-hour history window;
- pick one of 12 themes (pure-black high contrast by default; Tokyo Night, Catppuccin, Gruvbox,
  Nord, Solarized, …), all plain CSS in `extras/themes`;
- choose how often the page refreshes (down to 1 s; only changed parts are redrawn, and
  nothing refreshes while the tab is hidden).

The clock in the header uses a 12-hour format.

## How it fits together

```
 browser ──► glance-lab (Glance fork, :8000) ──► glance-lab-collector (127.0.0.1:8002, read-only)
                                                 ├─ /proc, nvidia-smi, statfs
                                                 ├─ ~/.claude/projects, ~/.codex/sessions,
                                                 │  ~/.gemini/antigravity-cli/conversations   (metadata)
                                                 ├─ TensorBoard / JSONL / MLflow runs, log files
                                                 └─ ~/.local/state/glance-lab/  ◄── feeders (run as you, outside any sandbox)
                                                        tmux-snapshot.tsv, tmux-panes/      tmux_feeder.sh
                                                        usage.json                          usage_snapshot.py (codexbar, agy)
```

The collector never runs commands on request and never writes anything; HTTP handlers only
read its in-memory cache. The two feeders are the only parts that touch tmux or your provider
logins, and they write only small files (session names, pane text, quota percentages; no
emails or tokens).

## Install

Requirements: Linux with systemd (WSL2 works with `systemd=true`), Go 1.27+, Python 3, curl.
Optional: `nvidia-smi`, `tmux`, the Antigravity CLI (`agy`), `bwrap`. The installer fetches the
latest [CodexBar](https://github.com/steipete/CodexBar) CLI from GitHub for the quota widget
(skip with `--no-codexbar`).

```sh
git clone https://github.com/lawchli/glance-lab && cd glance-lab
deploy/install.sh                 # builds, installs to ~/.local/share/glance-lab, starts user services
$EDITOR ~/.config/glance-lab/glance.yml ~/.config/glance-lab/collector.json
systemctl --user restart glance-lab-collector   # after editing collector.json (glance.yml reloads itself)
```

Open <http://127.0.0.1:8000/>. To reach it from other devices, set `GLANCE_LAB_HOST` in
`~/.config/glance-lab/glance-lab.env` to a private interface (for example your Tailscale IP) and
`systemctl --user restart glance-lab`.

Docker Compose is supported as an alternative. See **[docs/glance-lab/DEPLOY.md](docs/glance-lab/DEPLOY.md)**
for both paths, the optional bubblewrap sandbox, WSL notes, upgrades and removal.

## Dependencies

This repository holds only glance-lab's own code and the Glance code it extends. Everything else
is fetched when you build or install:

| Part | Stack | Third-party pieces |
|---|---|---|
| Dashboard (`glance-lab`) | Go, `html/template`, one static binary | Glance's Go modules from `go.mod`, downloaded by `go build`: yaml.v3, gjson, gopsutil, fsnotify, gofeed, utls, x/crypto, x/net, x/text |
| Charts | inline SVG built in Go (sparklines, area charts, ring gauges, block bars) | none, no chart library |
| Frontend | plain JavaScript modules and CSS served by the binary; no framework, no npm, no build step | Lucide icons (SVG, ISC) and a few font subsets (OFL), in the repo |
| Collector (`glance-lab-collector`) | Go standard library only | none |
| Feeders | bash (`tmux_feeder.sh`), Python 3 standard library (`usage_snapshot.py`) | `tmux`; CodexBar CLI and/or `agy` for quotas |
| Install | systemd user units, bash | CodexBar CLI, latest GitHub release, checked against its published sha256 |
| Docker option | `golang` build image, `debian:trixie-slim` runtime | NVIDIA Container Toolkit for GPUs |

## Configure

- `~/.config/glance-lab/glance.yml`: the page. Start from [config/glance.example.yml](config/glance.example.yml);
  widget options are in **[docs/glance-lab/WIDGETS.md](docs/glance-lab/WIDGETS.md)**, and every stock
  Glance widget and option in [docs/configuration.md](docs/configuration.md).
- `~/.config/glance-lab/collector.json`: what the collector reads. Start from
  [config/collector.example.json](config/collector.example.json); all keys are in
  [collector/README.md](collector/README.md).
- Themes: [docs/glance-lab/THEMES.md](docs/glance-lab/THEMES.md).

## Security and privacy

- The dashboard shows process lists, session names, short previews of recent agent events and
  the tail of tmux panes, and anyone who can open it can add or edit service cards. **Do not expose it to the internet.** Bind it to `127.0.0.1` or a
  private network (Tailscale, WireGuard), or turn on Glance's built-in authentication
  (`auth:` in glance.yml, see [docs/configuration.md](docs/configuration.md)).
- `lab-docker` is read-only by default (`allow-actions: false`). Enabling `allow-actions: true` grants container start/stop/restart/pause control to anyone who can reach the page—use Glance `auth:`, `protected:`, and optionally `docker-socket-proxy`.
- The collector listens on `127.0.0.1` only and its CORS list is empty by default.
- Agent event previews are single lines, length-limited and pass through a secret filter, but
  they are still your session content. Leave `claude_root` / `codex_root` / `agy_root` empty
  to switch session reading off, and list tmux sessions whose output should never be captured in
  `~/.local/state/glance-lab/tmux-panes.exclude`.
- Optional: run the collector inside bubblewrap (read-only, its own PID namespace, only the
  configured paths visible); see DEPLOY.md.

## Development

```sh
make test      # go test for the dashboard and the collector
make build     # build/glance-lab and build/glance-lab-collector
```

The fork keeps Glance's module path and layout so upstream changes merge cleanly; glance-lab code
lives in `internal/glance/*lab*`, `internal/glance/templates/lab-*.html`,
`internal/glance/static/css/widget-lab.css`, `collector/`, `extras/`, `scripts/` and `deploy/`.
It is based on Glance v0.8.8.

## License

AGPL-3.0, the same as Glance (see [LICENSE](LICENSE)). If you run a modified glance-lab as a
network service for other people, the AGPL asks you to offer them its source.
Bundled fonts, icons and theme palettes keep their own licenses; see
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

Not affiliated with Anthropic, OpenAI, Google or the Glance authors. Product names are used only
to say what the widgets read.
