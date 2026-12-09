# glance-lab widgets

All `lab-*` widgets accept Glance's common options (`title`, `cache`, `css-class`, …) and two
layout options:

| Option | Values | Meaning |
|---|---|---|
| `section` | `hw`, `sessions`, `portal`, `lab` | which header filter shows it (default: by widget type) |
| `span` | `1`, `2` | grid columns it takes (default 2 for `lab-training` and `lab-tensorboard`, else 1) |

Viewers can still move, hide, collapse and resize widgets in the page; that is kept in their browser.
Unless noted, they read the collector at `http://127.0.0.1:8002`; override with `url:`
(full endpoint) or `collector-url:` (base URL) where listed.

## Display options shared by the metric widgets

`lab-gpu`, `lab-system` / `lab-cpu` / `lab-memory` / `lab-disks` and `lab-usage` take:

| Option | Values | Meaning |
|---|---|---|
| `display` | `default`, `bar`, `graph`, `text`, `gauge`, `heatmap`, `compact`, `detailed` | how the whole widget is drawn (not every mode fits every widget) |
| `metrics` | map of metric → mode | per-metric override, e.g. `{vram: graph, temp: gauge}` |
| `show` | list of metrics | which metrics to show, in order |
| `history` | `5m`, `15m`, `30m`, `1h` | history window for curves (default `1h`) |
| `id` | string | stable key for the viewer's saved choices when the same widget type appears twice |

Metric names: `lab-gpu` → `util`, `vram`, `power`, `temp`, `clock`;
`lab-system` / `lab-cpu` / `lab-memory` / `lab-disks` → `memory`, `cpu`, `cores`, `load`, `disk`; `lab-usage` → `claude`, `codex`, `agy`.

Viewers can change all of this from the gear button on each widget. Their choices are kept in a
cookie in their browser; the YAML stays the default.

## lab-gpu

| Option | Default | |
|---|---|---|
| `url` | `…/api/gpu` | |
| `vram-threshold-gb` | 95% of each card | limit line on the VRAM meter; above it the card turns red |
| `temp-threshold-c` | `80` | temperature alert line |
| `default-power-limit` | `140` | watts, used when the driver reports no power limit (laptops, WSL) |
| `max-sm-clock` | `2600` | MHz, full scale of the clock meter |

## lab-system, lab-cpu, lab-memory, lab-disks

`lab-system` shows everything; the other three are the same widget limited to one area.

| Option | Default | |
|---|---|---|
| `url` | `…/api/system` | |
| `paths` | all | only these disk paths (as listed in the collector's `disk_paths`) |
| `mem-warn-pct` | `85` | memory warning line |
| `cpu-warn-pct` | `85` | CPU warning line |
| `load-warn` | | load average warning line |
| `c-drive-warn-gb` | `30` | WSL: warn when `/mnt/c` has less free space than this |

## lab-agents

| Option | Default | |
|---|---|---|
| `url` | `…/api/agents` | |
| `max-sessions` | `6` | sessions listed before "more" |

Shows running Claude Code, Codex and Antigravity processes (kind, mode, model, PID, uptime) and
recently modified sessions, with subagents folded under their parent. Expanding a session
shows its last few events (time, tool, one-line preview).

## lab-usage

| Option | Default | |
|---|---|---|
| `url` | `…/api/usage` | |
| `warn-pct` / `alert-pct` | `75` / `90` | colour thresholds for used percentage |

Needs the usage feeder (`scripts/usage_snapshot.py`). Codex usage also falls back to the latest
Codex rollout file when no snapshot exists.

## lab-tmux

| Option | Default | |
|---|---|---|
| `url` | `…/api/tmux` | |
| `roles` | none | labels for known sessions: list of `{session, label, pinned}`; `pinned` marks long-running ones |

Each session expands to its windows and panes (command, working directory); click a pane
to see its recent output. Needs `tmux_panes_dir` in the collector config and the
tmux feeder. Roles set here are also used by `lab-live`.

## lab-live

| Option | Default | |
|---|---|---|
| `collector-url` | `http://127.0.0.1:8002` | |
| `sessions` | none | tmux session names to tail |
| `logs` | none | log `name`s from the collector's `logs` list |
| `lines` | `4` | lines shown collapsed (max 150) |
| `expanded-lines` | `20` | lines shown expanded (max 150) |

## lab-training

| Option | Default | |
|---|---|---|
| `collector-url` | `http://127.0.0.1:8002` | |
| `smoothing` | `0.6` | EMA smoothing 0–0.99 (per series too) |
| `series` | | list of `{source, run, tag, smoothing}`; `source` is a `training` name from the collector config |

The widget lists every run and tag the collector found, so viewers can switch curves in the
page. From a terminal: `glance-lab-collector plot --run <run> --tag <tag>`.

## lab-tensorboard

| Option | Default | |
|---|---|---|
| `url` | `…/api/tensorboard` | |
| `tb-url` | `http://localhost:6006/` | link target (host is rewritten to the one in the address bar) |
| `tb-check-url` | `tb-url` | what the server pings for up/down |

## lab-services

```yaml
- type: lab-services
  groups:
    - title: Tools
      services:
        - title: Jupyter
          description: Notebooks
          url: http://localhost:8888/lab
          check-url: http://127.0.0.1:8888/api      # default: url
          icon: file-text
          optional: true      # show "not running" in grey instead of an error
          same-tab: false
          timeout: 3s
```

`services:` directly under the widget (without groups) also works. Link hosts are rewritten in
the browser to the host you opened the page with.

Cards can also be added, edited, reordered and deleted from the widget's menu in the page. A
port alone (`8888` or `8888/lab`) becomes `http://localhost:8888/lab`. Edits are saved as JSON in
`GLANCE_LAB_SERVICES_FILE` (systemd: `~/.local/state/glance-lab/services.json`) and then take the place
of the YAML list; "reset" in the menu deletes the file and goes back to the YAML.

Icons: `activity`, `bot`, `box`, `chart-line`, `compass`, `cpu`, `database`, `file-text`,
`flask-conical`, `folder-open`, `gauge`, `globe`, `gpu`, `grid-3x3`, `hard-drive`, `layers`,
`layout-dashboard`, `monitor`, `network`, `server`, `square-terminal`, `terminal`, `timer`,
`trending-up`, `zap` and the rest of `internal/glance/static/icons/lucide/`, plus aliases such
as `dashboard`, `grid`, `chart`, `tensorboard`, `report`.

## lab-metric

A single metric as a small card.

| Option | |
|---|---|
| `source` | `gpu.util`, `gpu.vram`, `gpu.power`, `gpu.temp`, `gpu.clock`, `system.cpu`, `system.cores`, `system.memory`, `system.load`, `system.disk.c`, `system.disk.wsl` (root disk), `system.disk:<path>`, `usage.<claude\|codex\|agy>.<5h\|weekly>` |
| `display`, `history` | as above |
| `label`, `icon` | override the defaults |
| `gpu-index` | which GPU (default 0) |
| `threshold`, `warn`, `max` | alert line, warning line, full scale |
| `url` | override the collector endpoint |

## lab-docker

Monitors Docker containers via the local Docker socket or a remote Docker Engine / `docker-socket-proxy` endpoint, with optional lifecycle controls, live CPU/memory stats, and expandable on-demand log tails.

| Option | Default | |
|---|---|---|
| `sock-path` | `$DOCKER_HOST` or `/var/run/docker.sock` | Unix socket path (`unix:///...` or `/...`) or remote `tcp://` / `http(s)://` URL (e.g. `tcp://docker-socket-proxy:2375`) |
| `allow-actions` | `false` | read-only by default; set `true` to show `start` / `stop` / `restart` / `pause` / `unpause` buttons and enable `POST /api/lab/docker/action` |
| `protected` | none | list of container names, IDs, 12-char IDs, Compose service names, or glob patterns (`*`) blocked from `stop`, `restart`, and `pause` (`start`/`unpause` remain allowed) |
| `running-only` | `false` | hide stopped/exited/created containers |
| `hide-by-default` | `false` | hide containers unless labeled `glance.hide: false` |
| `category` | none | only include containers matching `glance.category` |
| `show-stats` | `true` | fetch per-container CPU % and memory usage asynchronously (`one-shot=true`) |
| `stats-interval` | `10s` | minimum interval between background stats refreshes (min `3s`) |
| `stats-concurrency` | `4` | max concurrent `/stats` requests (`1`–`8`) |
| `log-lines` | `50` | lines fetched when expanding a container row (`1`–`200`) |
| `max-containers` | `8` | containers shown before folding the rest in `default` mode (`1`–`100`) |

Supported Docker container labels: `glance.name`, `glance.description`, `glance.url` (`http://`/`https://`), `glance.hide`, `glance.category`, `glance.protected: true` (blocks stop/restart/pause just like `protected:`), plus standard `com.docker.compose.project` and `com.docker.compose.service` badges.

**Security:** `allow-actions` defaults to `false`. When enabling `allow-actions: true`, keep Glance authentication enabled or bind only to loopback/private networks, list critical containers (such as `glance-lab`) under `protected:`, or route `sock-path` through `tecnativa/docker-socket-proxy` with `CONTAINERS=1`, `POST=1`, and only the operations you want exposed.
