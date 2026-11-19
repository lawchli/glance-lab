"""Write a small usage snapshot for the collector's /api/usage.

Runs OUTSIDE any sandbox, because the tools it calls read your provider logins:
  * `codexbar usage --format json`  (CodexBar CLI: Codex, Claude Code, Antigravity, ...)
  * `agy -p=/usage`                 (Antigravity CLI; optional, preferred for Antigravity numbers)

Only what the panel needs is written: provider, display name, plan, and for each quota
window its label, length, used percent and reset time. Account emails, identities and
everything else the tools print are dropped.

Usage:   python3 -I usage_snapshot.py <output.json>
Env:     GLANCE_LAB_CODEXBAR        codexbar binary (default: codexbar on PATH)
         GLANCE_LAB_AGY             Antigravity CLI binary (default: agy on PATH; "" disables)
         GLANCE_LAB_AGY_USAGE_MODEL model passed to `agy -p=/usage` (default: gemini-3.8-flash-low;
                                 /usage is answered locally, no model call is made)
         GLANCE_LAB_PROVIDERS       comma list of codexbar providers to keep (default: codex,claude,antigravity)
"""
import datetime
import json
import os
import shutil
import subprocess
import sys
import time

NAMES = {"codex": "Codex", "claude": "Claude Code", "antigravity": "Antigravity"}
KEEP = [p.strip() for p in os.environ.get("GLANCE_LAB_PROVIDERS", "codex,claude,antigravity").split(",") if p.strip()]


BUNDLED_CODEXBAR = os.path.expanduser("~/.local/share/glance-lab/codexbar/CodexBarCLI")


def which(env, default):
    value = os.environ.get(env)
    if value is not None:
        return shutil.which(value) if value else None
    found = shutil.which(default)
    if not found and default == "codexbar" and os.access(BUNDLED_CODEXBAR, os.X_OK):
        found = BUNDLED_CODEXBAR  # installed by deploy/install.sh
    return found


def epoch(s):
    try:
        return int(datetime.datetime.fromisoformat(str(s).replace("Z", "+00:00")).timestamp())
    except Exception:
        return None


def agy_usage():
    """Antigravity's own `/usage`. Lines: group, label, "NN%" remaining, reset time (ISO)."""
    agy = which("GLANCE_LAB_AGY", "agy")
    if not agy:
        return None
    model = os.environ.get("GLANCE_LAB_AGY_USAGE_MODEL", "gemini-3.8-flash-low")
    try:
        r = subprocess.run([agy, "--model", model, "-p=/usage"], capture_output=True, text=True, timeout=90, cwd="/tmp")
    except Exception:
        return None
    wins = []
    for line in r.stdout.splitlines():
        parts = line.split("\t")
        if len(parts) < 4 or not parts[2].strip().endswith("%"):
            continue
        group, label, pct, reset = (x.strip() for x in parts[:4])
        try:
            remaining = float(pct.rstrip("%"))
        except ValueError:
            continue
        g = group.lower()
        name = "Argon" if "argon" in g else "Claude/GPT" if "claude" in g else "Gemini" if "gemini" in g else group[:30]
        minutes = 300 if "five hour" in label.lower() else 10080 if "weekly" in label.lower() else 0
        wins.append({"label": name, "window_minutes": minutes, "used_percent": round(100 - remaining, 1), "resets_at": epoch(reset)})
    if not wins:
        return None
    return {"provider": "antigravity", "name": NAMES["antigravity"], "plan": "", "source": "agy /usage", "windows": wins}


def codexbar_usage():
    codexbar = which("GLANCE_LAB_CODEXBAR", "codexbar")
    if not codexbar:
        return []
    try:
        r = subprocess.run([codexbar, "usage", "--format", "json"], capture_output=True, text=True, timeout=120)
        data = json.loads(r.stdout or "[]")
    except Exception:
        return []
    providers = []
    for p in data if isinstance(data, list) else []:
        pid = p.get("provider")
        if pid not in KEEP:
            continue
        u = p.get("usage") or {}
        labels = p.get("rateWindowLabels") or {}
        wins = []
        # codexbar's antigravity primary/secondary duplicate its extra windows with wrong lengths; prefer the extra ones there.
        base_keys = () if (pid == "antigravity" and u.get("extraRateWindows")) else ("primary", "secondary", "tertiary")
        for k in base_keys:
            w = u.get(k)
            if not isinstance(w, dict) or w.get("usedPercent") is None:
                continue
            wins.append({"label": str(labels.get(k) or k)[:40], "window_minutes": int(w.get("windowMinutes") or 0),
                         "used_percent": round(float(w["usedPercent"]), 1), "resets_at": epoch(w.get("resetsAt"))})
        for x in u.get("extraRateWindows") or []:
            w = (x or {}).get("window") or {}
            if w.get("usedPercent") is None:
                continue
            wins.append({"label": str(x.get("title") or x.get("id") or "extra")[:40], "window_minutes": int(w.get("windowMinutes") or 0),
                         "used_percent": round(float(w["usedPercent"]), 1), "resets_at": epoch(w.get("resetsAt")), "extra": True})
        plan = u.get("loginMethod") if pid != "antigravity" else ""
        item = {"provider": pid, "name": NAMES.get(pid, pid), "plan": str(plan or "")[:30], "windows": wins}
        rc = p.get("resetCredits") or {}
        if rc.get("available") is not None:
            item["reset_credits"] = {"available": int(rc.get("available") or 0), "next_expires_at": epoch(rc.get("nextExpiresAt"))}
        cr = p.get("credits") or {}
        if cr:
            item["credits"] = {"available": bool(cr.get("creditsAvailable")), "remaining": cr.get("remaining")}
        pc = u.get("providerCost") or {}
        if pc:
            item["extra_usage"] = {"used": pc.get("used"), "limit": pc.get("limit"), "unit": str(pc.get("currencyCode") or "")[:20],
                                   "period": str(pc.get("period") or "")[:30]}
        pace = {k: str((v or {}).get("summary") or "")[:80] for k, v in (p.get("pace") or {}).items() if (v or {}).get("summary")}
        if pace:
            item["pace"] = pace
        providers.append(item)
    return providers


def main(out):
    providers = codexbar_usage()
    agy = agy_usage() if "antigravity" in KEEP else None
    if agy:
        providers = [p for p in providers if p["provider"] != "antigravity"] + [agy]
    if not providers:
        return  # keep the previous file; the collector marks it stale by age
    os.makedirs(os.path.dirname(os.path.abspath(out)), exist_ok=True)
    tmp = out + ".tmp"
    with open(tmp, "w") as f:
        json.dump({"updated_at": int(time.time()), "providers": providers}, f)
    os.replace(tmp, out)


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: usage_snapshot.py <output.json>")
    main(sys.argv[1])
