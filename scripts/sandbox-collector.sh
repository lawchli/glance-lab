#!/usr/bin/env bash
# Optional hardening: run the collector inside bubblewrap (bwrap).
#   sandbox-collector.sh <glance-lab-collector binary> <collector.json>
# Inside the sandbox the collector sees a read-only system, an empty home, and only the
# paths named in its config (session roots, training roots, log files, state files, disks),
# all read-only. It gets its own PID namespace, so it cannot signal your processes; the
# host /proc is mounted read-only at /hostproc for process and CPU sampling.
# Network is shared with the host (it listens on 127.0.0.1).
set -euo pipefail
BIN=${1:?collector binary}; CFG=${2:?collector config}
command -v bwrap >/dev/null || { echo "bwrap not found; install bubblewrap or run the collector directly" >&2; exit 1; }
RUN=${XDG_RUNTIME_DIR:-/tmp}/glance-lab; mkdir -p "$RUN"; chmod 700 "$RUN"
SBCFG=$RUN/collector.sandbox.json

# Read the config, write a copy with proc_root=/hostproc, and print the paths to bind (NUL separated).
mapfile -d '' BINDS < <(python3 -I - "$CFG" "$SBCFG" <<'EOF'
import json, os, sys
src, dst = sys.argv[1], sys.argv[2]
c = json.load(open(src))
home = os.path.expanduser("~")
def ex(p): return os.path.expanduser(p) if isinstance(p, str) and p else ""
# Same defaults as the collector (collector/config.go) for keys the config leaves out.
DEFAULTS = {"claude_root": "~/.claude/projects", "codex_root": "~/.codex/sessions",
            "agy_root": "~/.gemini/antigravity-cli/conversations", "tensorboard_root": "~/runs",
            "tmux_panes_dir": "", "tmux_snapshot": "~/.local/state/glance-lab/tmux-snapshot.tsv", "usage_snapshot": ""}
paths = set()
for k in ("claude_root", "codex_root", "agy_root", "tensorboard_root", "tmux_panes_dir"):
    paths.add(ex(c.get(k, DEFAULTS[k])))
for k in ("tmux_snapshot", "usage_snapshot"):
    p = ex(c.get(k, DEFAULTS[k]))
    if p: paths.add(os.path.dirname(p))
for t in c.get("training") or []:
    paths.add(ex(t.get("root")))
for l in c.get("logs") or []:
    p = ex(l.get("path") or l.get("glob"))
    while any(ch in p for ch in "*?["): p = os.path.dirname(p)
    paths.add(p if l.get("glob") else os.path.dirname(p))
for d in c.get("disk_paths") or ["/"]:
    paths.add(ex(d))
smi = ex(c.get("nvidia_smi", ""))
if smi.startswith("/"): paths.add(os.path.dirname(smi))
c["proc_root"] = "/hostproc"
json.dump(c, open(dst, "w"))
for p in sorted(x for x in paths if x and os.path.exists(x) and x not in ("/", "/usr", "/etc", "/sys")):
    sys.stdout.write(os.path.realpath(p) + "\0")
EOF
)

A=(--die-with-parent --new-session --unshare-pid --unshare-ipc --unshare-uts
   --ro-bind /usr /usr --symlink usr/bin /bin --symlink usr/lib /lib --symlink usr/lib64 /lib64 --symlink usr/sbin /sbin
   --ro-bind /etc /etc --ro-bind /sys /sys --proc /proc --ro-bind /proc /hostproc --dev /dev
   --tmpfs /tmp --tmpfs /run --tmpfs "$HOME"
   --ro-bind "$BIN" "$BIN" --ro-bind "$SBCFG" "$SBCFG"
   --setenv HOME "$HOME" --setenv PATH /usr/local/bin:/usr/bin:/bin:/usr/lib/wsl/lib)
for d in /dev/dxg /dev/nvidiactl /dev/nvidia-uvm /dev/nvidia-uvm-tools /dev/nvidia[0-9]*; do
  if [ -e "$d" ]; then A+=(--dev-bind "$d" "$d"); fi
done
for p in "${BINDS[@]}"; do A+=(--ro-bind "$p" "$p"); done
exec bwrap "${A[@]}" "$BIN" -config "$SBCFG"
