#!/usr/bin/env bash
# Trusted helper that runs OUTSIDE the collector's sandbox (it needs your tmux socket).
# Writes what the collector reads about tmux, without the collector ever
# touching the tmux socket:
#   $TMUX_FEED_SNAPSHOT            sessions (tmux_snapshot)
#   $TMUX_FEED_PANES_DIR/index.tsv  active pane per session (tmux_panes_dir)
#   $TMUX_FEED_PANES_DIR/windows.tsv every window and pane
#   $TMUX_FEED_PANES_DIR/pane-N.txt  last lines of pane %N
# Run it in a loop (default) or once with --once.
# Sessions listed one per line in $GLANCE_LAB_STATE/tmux-panes.exclude still appear in the
# session list, but their pane output is never captured.
set -uo pipefail
umask 077

STATE=${GLANCE_LAB_STATE:-$HOME/.local/state/glance-lab}
SNAPSHOT=${TMUX_FEED_SNAPSHOT:-$STATE/tmux-snapshot.tsv}
PANES_DIR=${TMUX_FEED_PANES_DIR:-$STATE/tmux-panes}
INTERVAL=${TMUX_FEED_INTERVAL:-${GLANCE_LAB_TMUX_INTERVAL:-5}}
LINES=${TMUX_FEED_LINES:-${GLANCE_LAB_TMUX_LINES:-200}}
EXCLUDE=${TMUX_FEED_EXCLUDE:-$STATE/tmux-panes.exclude}

# tmux escapes control characters in -F output (a tab can come out as "_"),
# so fields are joined with a printable marker and split afterwards. The unit
# separator is used for `read` because, unlike tab, empty fields survive it.
SEP='<|>'
US=$'\x1f'
mkdir -p "$(dirname "$SNAPSHOT")" "$PANES_DIR"

clean() { # strip tabs and newlines out of a field
  local s=${1//$'\t'/ }
  printf '%s' "${s//$'\n'/ }"
}

capture() { # pane_id dest; sets CAPTURED to the line count
  local tmp="$2.tmp.$$"
  if ! tmux capture-pane -p -J -t "$1" -S "-$LINES" 2>/dev/null |
    awk '{ a[NR] = $0 } NF { last = NR } END { for (i = 1; i <= last; i++) print a[i] }' >"$tmp"; then
    rm -f "$tmp"
    return 1
  fi
  CAPTURED=$(wc -l <"$tmp")
  if cmp -s "$tmp" "$2"; then rm -f "$tmp"; else mv -f "$tmp" "$2"; fi
}

feed() {
  local now tmp windows index listing
  now=$(date +%s)

  tmp="$SNAPSHOT.tmp.$$"
  tmux list-sessions -F "#{session_name}${SEP}#{session_windows}${SEP}#{session_created}${SEP}#{session_attached}${SEP}#{session_activity}" 2>/dev/null |
    awk '{ gsub(/\t/, " "); gsub(/<\|>/, "\t"); print }' >"$tmp" || : >"$tmp"
  mv -f "$tmp" "$SNAPSHOT"

  listing=$(tmux list-panes -a -F "#{pane_id}${SEP}#{session_name}${SEP}#{window_index}${SEP}#{window_name}${SEP}#{window_active}${SEP}#{pane_index}${SEP}#{pane_active}${SEP}#{pane_current_command}${SEP}#{pane_current_path}" 2>/dev/null |
    awk '{ gsub(/<\|>/, "\037"); print }') || listing=""
  windows="$PANES_DIR/windows.tsv.tmp.$$"
  index="$PANES_DIR/index.tsv.tmp.$$"
  printf 'session_name\twindow_index\twindow_name\twindow_active\tpane_index\tpane_active\tcommand\tpath\tfilename\tcaptured_at\tline_count\n' >"$windows"
  printf 'session_name\tfilename\tcaptured_at\tline_count\n' >"$index"
  declare -A keep=()
  local id sess win wname wact pidx pact cmd path file at n
  while IFS="$US" read -r id sess win wname wact pidx pact cmd path; do
    [ -n "$id" ] || continue
    file="pane-${id#%}.txt"
    if [ -f "$EXCLUDE" ] && grep -qxF -- "$sess" "$EXCLUDE"; then
      file="" at=0 n=0
    elif capture "$id" "$PANES_DIR/$file"; then
      at=$now n=$CAPTURED
      keep[$file]=1
    else
      file="" at=0 n=0
    fi
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$(clean "$sess")" "$win" "$(clean "$wname")" "$wact" "$pidx" "$pact" "$(clean "$cmd")" "$(clean "$path")" "$file" "$at" "$n" >>"$windows"
    if [ "$wact" = 1 ] && [ "$pact" = 1 ] && [ -n "$file" ]; then
      printf '%s\t%s\t%s\t%s\n' "$(clean "$sess")" "$file" "$at" "$n" >>"$index"
    fi
  done <<<"$listing"
  mv -f "$windows" "$PANES_DIR/windows.tsv"
  mv -f "$index" "$PANES_DIR/index.tsv"

  local f
  for f in "$PANES_DIR"/pane-*.txt; do
    [ -e "$f" ] || continue
    [ -n "${keep[${f##*/}]:-}" ] || rm -f "$f"
  done
}

if [ "${1:-}" = "--once" ]; then
  feed
  exit 0
fi
while :; do
  feed
  sleep "$INTERVAL"
done
