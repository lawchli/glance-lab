# glance-lab-collector

A small read-only monitoring backend for Linux and WSL2, written with the Go standard library.
It samples in the background and serves the cached results as JSON; HTTP requests never start
commands, scan files or call upstream services.

```sh
go build -o glance-lab-collector .
./glance-lab-collector -config ../config/collector.example.json      # listens on 127.0.0.1:8002
./glance-lab-collector plot --run <run> --tag train/loss               # a training curve in the terminal
```

Configuration is read once at start-up; unknown keys are an error. `~/` is expanded, `$VAR` is not.

| Key | Default | |
|---|---|---|
| `listen` | `127.0.0.1:8002` | |
| `allowed_origins` | `[]` | exact browser origins allowed by CORS (glance-lab itself reads server-side and needs none) |
| `sample_seconds` / `history_seconds` / `metadata_seconds` | `2` / `3600` / `10` | sampling, history length, session and training scan interval |
| `proc_root` / `hwmon_root` | `/proc` / `/sys/class/hwmon` | |
| `disk_paths` | `["/"]` | paths to `statfs`; add `/mnt/c` on WSL |
| `nvidia_smi` | `""` | empty: `nvidia-smi` on PATH, then `/usr/lib/wsl/lib/nvidia-smi` |
| `tmux_snapshot` | `~/.local/state/glance-lab/tmux-snapshot.tsv` | written by `scripts/tmux_feeder.sh` |
| `tmux_panes_dir` | `""` | every window and pane (`windows.tsv`) and pane output from the same feeder; empty disables |
| `usage_snapshot` | `""` | written by `scripts/usage_snapshot.py`; empty: Codex usage from its rollout files only |
| `claude_root` / `codex_root` / `agy_root` | `~/.claude/projects` / `~/.codex/sessions` / `~/.gemini/antigravity-cli/conversations` | session folders; empty string disables |
| `session_limit` / `session_recent_seconds` | `100` / `86400` | |
| `logs` | `[]` | up to 100 `{name, path or glob, kind}`; a glob picks the newest matching file |
| `training` | `null` | up to 32 `{type: tensorboard\|wandb\|mlflow\|jsonl, name, root}`; `null` registers `tensorboard_root` as `tensorboard`, `[]` disables |
| `tensorboard_root` | `~/runs` | |
| `tail_lines`, `tmux_stale_seconds`, `usage_stale_seconds` | `20`, `60`, `900` | |
| `experiments_url`, `experiments_seconds` | `""`, `10` | optional: proxy another JSON status endpoint at `/api/experiments` |

Endpoints (all `GET`, JSON, Unix-second timestamps, every source carries
`available` / `stale` / `updated_at`):

`/api/gpu`, `/api/system`, `/api/tmux`, `/api/tmux/{session}/tail?pane=<window>.<pane>`, `/api/agents`, `/api/usage`,
`/api/logs`, `/api/logs/{name}/tail`, `/api/tensorboard`, `/api/training/runs`,
`/api/training/series`, `/api/experiments`, `/api/all`, `/healthz`, `/metrics` (Prometheus text).

Field-by-field documentation with examples is in [API.zh-CN.md](API.zh-CN.md) (Chinese).

What it reads, and what it does not:

- Agent processes: argv[0], `--model` and the Claude Code session ID only; prompts and other
  arguments are dropped.
- Sessions: file names, sizes and times; for sessions changed in the last 10 minutes, the last
  few events (time, type, tool name, one-line preview with secrets masked).
- Training data: TensorBoard event files, W&B's local `run-*.wandb` files (online and offline
  runs; no wandb install, login or network), MLflow file stores, and `metrics.jsonl`/CSV. Only
  numeric scalars are read.
- tmux and quotas only through the files the feeders write. It never connects to tmux and
  never sees provider credentials.
- Logs and panes: the visible tail, ANSI codes stripped. Only point it at output you are happy
  to show on the dashboard.
