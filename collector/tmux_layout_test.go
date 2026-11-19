package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTmuxWindowsLayoutAndPaneTail(t *testing.T) {
	dir := t.TempDir()
	at := time.Now().Unix()
	ts := itoa64
	rows := []string{
		"session_name\twindow_index\twindow_name\twindow_active\tpane_index\tpane_active\tcommand\tpath\tfilename\tcaptured_at\tline_count",
		"train\t1\teval \"x\"\t1\t1\t1\tpython\t/home/user\tpane-2.txt\t" + ts(at) + "\t2",
		"train\t0\ttrain\t0\t0\t1\tbash\t/home/user\tpane-0.txt\t" + ts(at) + "\t3",
		"train\t1\teval \"x\"\t1\t0\t0\tsleep\t\t\t0\t0",
		"train\t2\tbad\t0\t0\t1\tbash\t/\t../outside\t" + ts(at) + "\t1",
		"short\trow",
		"other\tx\tnot-a-number\t1\t0\t1\tbash\t/\tpane-9.txt\t" + ts(at) + "\t1",
	}
	writeTest(t, filepath.Join(dir, "windows.tsv"), strings.Join(rows, "\n")+"\n")
	writeTest(t, filepath.Join(dir, "pane-0.txt"), "step 1/4\nstep 2/4\nstep 3/4\n")
	writeTest(t, filepath.Join(dir, "pane-2.txt"), "evaluating\ndone\n")
	snapshot := filepath.Join(dir, "sessions.tsv")
	writeTest(t, snapshot, "train\t3\t1\t0\t1\nempty\t1\t1\t0\t1\n")

	c := defaults()
	c.TmuxSnapshot, c.TmuxPanesDir, c.TailLines = snapshot, dir, 5
	cache := newCache()
	sampleTmux(c, cache)
	var tmux TmuxSnapshot
	if err := json.Unmarshal(cache.get("tmux"), &tmux); err != nil || len(tmux.Sessions) != 2 {
		t.Fatal(tmux, err)
	}
	s := tmux.Sessions[0]
	if len(s.WindowList) != 3 || s.WindowList[0].Index != 0 || s.WindowList[1].Name != `eval "x"` || !s.WindowList[1].Active {
		t.Fatalf("windows: %+v", s.WindowList)
	}
	w1 := s.WindowList[1]
	if len(w1.Panes) != 2 || w1.Panes[0].Index != 0 || w1.Panes[0].CapturedAt != 0 || w1.Panes[1].Command != "python" || w1.Panes[1].LineCount != 2 {
		t.Fatalf("window 1 panes: %+v", w1.Panes)
	}
	if p := s.WindowList[0].Panes[0]; p.Progress == nil || p.Progress.Percent != 75 {
		t.Fatalf("progress: %+v", p)
	}
	if len(s.WindowList[2].Panes) != 1 || s.WindowList[2].Panes[0].CapturedAt != 0 {
		t.Fatalf("unsafe file was read: %+v", s.WindowList[2])
	}
	// No index.tsv: the session pane falls back to the active pane of the active window.
	if s.Pane == nil || strings.Join(s.Pane.Tail, "|") != "evaluating|done" {
		t.Fatalf("session pane: %+v", s.Pane)
	}
	if tmux.Sessions[1].WindowList != nil || tmux.Sessions[1].Pane != nil {
		t.Fatalf("empty session: %+v", tmux.Sessions[1])
	}

	if err := os.Remove(filepath.Join(dir, "pane-0.txt")); err != nil {
		t.Fatal(err)
	}
	h := handler(cache, c)
	for path, want := range map[string]struct {
		code int
		body string
	}{
		"/api/tmux/train/tail?pane=0.0":         {200, `"tail":["step 1/4","step 2/4","step 3/4"]`},
		"/api/tmux/train/tail?pane=0.0&lines=1": {200, `"tail":["step 3/4"]`},
		"/api/tmux/train/tail":                  {200, `"tail":["evaluating","done"]`},
		"/api/tmux/train/tail?pane=1.0":         {404, ""},
		"/api/tmux/train/tail?pane=9.9":         {404, ""},
		"/api/tmux/train/tail?pane=../x":        {400, ""},
		"/api/tmux/train/tail?pane=1":           {400, ""},
		"/api/tmux/empty/tail?pane=0.0":         {404, ""},
	} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != want.code || !strings.Contains(r.Body.String(), want.body) {
			t.Fatal(path, r.Code, r.Body.String())
		}
	}
}

func itoa64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
