package main

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProgress(t *testing.T) {
	cases := []struct {
		line    string
		percent float64
	}{
		{"45%|████     | 450/1000 [00:20<00:40, 24it/s]", 45},
		{"step 1234/7000", 100.0 * 1234 / 7000},
		{"Epoch 3/10", 30},
		{"iteration [12/40]", 30},
		{"complete (23.5%)", 23.5},
		{"step: 0 / 9", 0},
		{"Epoch 0/0", -1},
		{"invalid progress 101%", -1},
		{"-19%", -1},
		{"no progress here", -1},
	}
	for _, tc := range cases {
		p := detectProgress([]string{tc.line, "ordinary output"})
		if tc.percent < 0 {
			if p != nil {
				t.Errorf("%q: %+v", tc.line, p)
			}
		} else if p == nil || math.Abs(p.Percent-tc.percent) > 1e-9 || p.Raw != tc.line {
			t.Errorf("%q: %+v", tc.line, p)
		}
	}
	lines := outputLines([]byte("\x1b[31m10%\x1b[0m\r\x1b]0;window title\x07step 2/4\r\n\x1b(Bnormal\n"))
	if p := detectProgress(lines); p == nil || p.Percent != 50 || p.Raw != "step 2/4" || lines[2] != "normal" {
		t.Fatalf("output: %q progress: %+v", lines, p)
	}
}

func TestPaneIndexAndCachedTail(t *testing.T) {
	now := time.Unix(1795058323, 0)
	sample := readTmuxPanes("samples/tmux-panes", now, 60)
	if len(sample) != 2 || sample["train"].CapturedAt != 1795058322 || sample["train"].Stale || len(sample["train"].Tail) != maxTailLines {
		t.Fatalf("sample panes: count=%d train lines=%d", len(sample), len(sample["train"].Tail))
	}

	dir := t.TempDir()
	writeTest(t, filepath.Join(dir, "index.tsv"), "session_name\tfilename\tcaptured_at\tline_count\nname with spaces\tpane.txt\t1795058322\t3\nunsafe\t../outside\t1795058322\t9\nlink\tlink\t1795058322\t1\n")
	writeTest(t, filepath.Join(dir, "pane.txt"), "first\nsecond\nstep 3/4\n")
	if err := os.Symlink("pane.txt", filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(dir, "sessions.tsv")
	writeTest(t, snapshot, "name with spaces\t1\t1\t0\t1\n")
	c := defaults()
	c.TmuxSnapshot, c.TmuxPanesDir, c.TailLines = snapshot, dir, 1
	cache := newCache()
	sampleTmux(c, cache)
	var tmux TmuxSnapshot
	if err := json.Unmarshal(cache.get("tmux"), &tmux); err != nil || len(tmux.Sessions) != 1 || tmux.Sessions[0].Pane == nil || len(tmux.Sessions[0].Pane.Tail) != 1 {
		t.Fatal(tmux, err)
	}
	if err := os.Remove(filepath.Join(dir, "pane.txt")); err != nil {
		t.Fatal(err)
	}
	h := handler(cache, c)
	for path, code := range map[string]int{"/api/tmux/name%20with%20spaces/tail?lines=200": 200, "/api/tmux/unsafe/tail": 404, "/api/tmux/link/tail": 404, "/api/tmux/name%20with%20spaces/tail?lines=0": 400} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != code || (code == 200 && !strings.Contains(r.Body.String(), `"tail":["first","second","step 3/4"]`)) {
			t.Fatal(path, r.Code, r.Body.String())
		}
	}
}

func TestLogsNewestRotationAndByteLimit(t *testing.T) {
	dir := t.TempDir()
	oldPath, latest := filepath.Join(dir, "nohup.1"), filepath.Join(dir, "nohup.2")
	writeTest(t, oldPath, "old")
	now := time.Now()
	if err := os.Chtimes(oldPath, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	writeTest(t, latest, "old boundary\n"+strings.Repeat("x", logTailBytes)+"\n\x1b[1mEpoch 3/4\x1b[0m\nlast")
	c := defaults()
	c.TailLines = 1
	c.Logs = []LogConfig{{Name: "train", Glob: filepath.Join(dir, "nohup.*"), Kind: "training"}, {Name: "missing", Path: filepath.Join(dir, "missing")}}
	cache := newCache()
	sampleLogs(c, cache)
	var logs LogsSnapshot
	if err := json.Unmarshal(cache.get("logs"), &logs); err != nil || len(logs.Logs) != 2 {
		t.Fatal(logs, err)
	}
	f := logs.Logs[0]
	if f.Path != latest || f.Size < logTailBytes || len(f.Tail) != 1 || f.Tail[0] != "last" || f.Progress == nil || f.Progress.Raw != "Epoch 3/4" || logs.Logs[1].Available {
		t.Fatalf("%+v", logs.Logs)
	}
	if err := os.Remove(latest); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRecorder()
	handler(cache, c).ServeHTTP(r, httptest.NewRequest("GET", "/api/logs/train/tail?lines=2", nil))
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"tail":["Epoch 3/4","last"]`) {
		t.Fatal(r.Code, r.Body.String())
	}
}
