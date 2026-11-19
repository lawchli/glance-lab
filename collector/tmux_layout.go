package main

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Optional windows.tsv in tmux_panes_dir describes every window and pane:
//
//	session_name window_index window_name window_active pane_index pane_active command path filename captured_at line_count
//
// filename may be empty when the pane was not captured. Lines that do not
// parse are skipped one by one, so a stray quote or tab in a window name only
// drops that pane.

type TmuxWindow struct {
	Index  int            `json:"index"`
	Name   string         `json:"name"`
	Active bool           `json:"active"`
	Panes  []TmuxPaneInfo `json:"panes"`
}

type TmuxPaneInfo struct {
	Index      int       `json:"index"`
	Active     bool      `json:"active"`
	Command    string    `json:"command,omitempty"`
	Path       string    `json:"path,omitempty"`
	CapturedAt int64     `json:"captured_at,omitempty"`
	LineCount  int       `json:"line_count,omitempty"`
	Stale      bool      `json:"stale,omitempty"`
	Progress   *Progress `json:"progress,omitempty"`
}

type paneLayoutEntry struct {
	session, windowName, command, path, file string
	window, pane                             int
	windowActive, paneActive                 bool
	capturedAt                               int64
	lineCount                                int
}

const windowsFieldCount = 11

func parsePaneLayout(r io.Reader) []paneLayoutEntry {
	var out []paneLayoutEntry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() {
		f := strings.Split(strings.TrimSuffix(sc.Text(), "\r"), "\t")
		if len(f) != windowsFieldCount || f[0] == "" || (f[0] == "session_name" && f[1] == "window_index") {
			continue
		}
		w, e1 := strconv.Atoi(f[1])
		p, e2 := strconv.Atoi(f[4])
		if e1 != nil || e2 != nil || w < 0 || p < 0 {
			continue
		}
		e := paneLayoutEntry{session: f[0], window: w, windowName: f[2], windowActive: f[3] == "1", pane: p, paneActive: f[5] == "1", command: f[6], path: f[7]}
		if file := f[8]; file != "" {
			at, e3 := strconv.ParseInt(f[9], 10, 64)
			n, e4 := strconv.Atoi(f[10])
			if file != "." && file != ".." && file == filepath.Base(file) && e3 == nil && e4 == nil && at > 0 && n >= 0 {
				if !strings.HasSuffix(file, ".txt") {
					file += ".txt"
				}
				e.file, e.capturedAt, e.lineCount = file, at, n
			}
		}
		out = append(out, e)
	}
	return out
}

func paneKey(session string, window, pane int) string {
	return session + "\x00" + strconv.Itoa(window) + "." + strconv.Itoa(pane)
}

// readTmuxWindows returns the window list per session and the captured tail of
// every pane, keyed by paneKey.
func readTmuxWindows(dir string, now time.Time, staleSeconds int) (map[string][]TmuxWindow, map[string]TmuxPane) {
	layout, tails := map[string][]TmuxWindow{}, map[string]TmuxPane{}
	if dir == "" {
		return layout, tails
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return layout, tails
	}
	defer root.Close()
	f, info, err := openRegular(root, "windows.tsv")
	if err != nil {
		return layout, tails
	}
	defer f.Close()
	if info.Size() > 1<<20 {
		return layout, tails
	}
	type winKey struct {
		session string
		index   int
	}
	windows := map[winKey]*TmuxWindow{}
	var order []winKey
	for _, e := range parsePaneLayout(io.LimitReader(f, 1<<20)) {
		k := winKey{e.session, e.window}
		w := windows[k]
		if w == nil {
			w = &TmuxWindow{Index: e.window, Name: e.windowName, Active: e.windowActive, Panes: []TmuxPaneInfo{}}
			windows[k] = w
			order = append(order, k)
		}
		info := TmuxPaneInfo{Index: e.pane, Active: e.paneActive, Command: e.command, Path: e.path}
		if e.file != "" {
			if data, _, err := boundedTail(root, e.file, logTailBytes, "\n\r"); err == nil {
				pane := TmuxPane{TextTail: makeTextTail(data), CapturedAt: e.capturedAt, LineCount: e.lineCount, Stale: now.Unix()-e.capturedAt > int64(staleSeconds)}
				tails[paneKey(e.session, e.window, e.pane)] = pane
				info.CapturedAt, info.LineCount, info.Stale, info.Progress = pane.CapturedAt, pane.LineCount, pane.Stale, pane.Progress
			}
		}
		w.Panes = append(w.Panes, info)
	}
	for _, k := range order {
		w := windows[k]
		sort.Slice(w.Panes, func(i, j int) bool { return w.Panes[i].Index < w.Panes[j].Index })
		layout[k.session] = append(layout[k.session], *w)
	}
	for s := range layout {
		ws := layout[s]
		sort.Slice(ws, func(i, j int) bool { return ws[i].Index < ws[j].Index })
	}
	return layout, tails
}

// activePaneTail picks the tail of the pane tmux shows when the session is
// attached: the active pane of the active window.
func activePaneTail(session string, windows []TmuxWindow, tails map[string]TmuxPane) (TmuxPane, bool) {
	for _, w := range windows {
		if !w.Active {
			continue
		}
		for _, p := range w.Panes {
			if p.Active {
				t, ok := tails[paneKey(session, w.Index, p.Index)]
				return t, ok
			}
		}
	}
	return TmuxPane{}, false
}

func validPaneTarget(s string) (int, int, bool) {
	a, b, ok := strings.Cut(s, ".")
	if !ok || len(a) == 0 || len(a) > 4 || len(b) == 0 || len(b) > 4 {
		return 0, 0, false
	}
	w, e1 := strconv.Atoi(a)
	p, e2 := strconv.Atoi(b)
	if e1 != nil || e2 != nil || w < 0 || p < 0 {
		return 0, 0, false
	}
	return w, p, true
}
