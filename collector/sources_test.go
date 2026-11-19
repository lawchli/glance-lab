package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTmuxSample(t *testing.T) {
	items, e := parseTmux(strings.NewReader(fixture(t, "tmux-snapshot.tsv")))
	if e != nil || len(items) != 5 || items[0].SessionName != "0" || items[4].SessionName != "portal" || items[0].Created != 1794994194 {
		t.Fatal(items, e)
	}
	items, e = parseTmux(strings.NewReader("session_name\twindows\tcreated\tattached\tactivity\nname\t1\t2\t0\t3\n"))
	if e != nil || len(items) != 1 {
		t.Fatal(items, e)
	}
	for _, s := range []string{"a\t1\t2", "a\tbad\t2\t0\t3", "a\t-1\t2\t0\t3"} {
		if _, e := parseTmux(strings.NewReader(s)); e == nil {
			t.Fatal("invalid TSV accepted")
		}
	}
}
func TestTmuxStaleness(t *testing.T) {
	c := defaults()
	c.TmuxSnapshot = filepath.Join(t.TempDir(), "snapshot.tsv")
	writeTest(t, c.TmuxSnapshot, fixture(t, "tmux-snapshot.tsv"))
	past := time.Now().Add(-2 * time.Minute)
	if e := os.Chtimes(c.TmuxSnapshot, past, past); e != nil {
		t.Fatal(e)
	}
	cache := newCache()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); tmuxLoop(ctx, c, cache) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool { return strings.Contains(string(cache.get("tmux")), "too old") })
	var s TmuxSnapshot
	if e := json.Unmarshal(cache.get("tmux"), &s); e != nil || !s.Stale || !s.Available || s.UpdatedAt != past.Unix() || len(s.Sessions) != 5 {
		t.Fatal(s, e)
	}
}
func TestTensorboardMetadata(t *testing.T) {
	root := t.TempDir()
	writeTest(t, filepath.Join(root, "a", "events.out.tfevents.first"), "abc")
	writeTest(t, filepath.Join(root, "a", "events.out.tfevents.second"), "defg")
	writeTest(t, filepath.Join(root, "a", "ignored"), "noise")
	writeTest(t, filepath.Join(root, "b", "subrun", "events.out.tfevents.third"), "x")
	if e := os.Symlink("/no-such-file", filepath.Join(root, "events.out.tfevents.link")); e != nil {
		t.Fatal(e)
	}
	runs, e := scanRuns(root)
	if e != nil || len(runs) != 2 {
		t.Fatal(runs, e)
	}
	for _, run := range runs {
		if run.Name == "a" && (run.EventFiles != 2 || run.TotalSize != 7 || run.ScalarsAvailable) {
			t.Fatal(run)
		}
	}
}
func TestExperimentsKeepsLastSuccess(t *testing.T) {
	mode := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case 0:
			_, _ = w.Write([]byte(`{"job":"training","nested":[1,2]}`))
		case 1:
			http.Error(w, "private upstream error", 503)
		case 2:
			_, _ = w.Write([]byte("not json"))
		case 3:
			_, _ = w.Write([]byte(strings.Repeat(" ", 4<<20) + "null"))
		}
	}))
	defer up.Close()
	client := up.Client()
	last := ExperimentsSnapshot{Data: json.RawMessage("null")}
	last = fetchExperiments(context.Background(), client, up.URL, last)
	if !last.Available || last.Stale || last.UpdatedAt == 0 {
		t.Fatal(last)
	}
	original := string(last.Data)
	updated := last.UpdatedAt
	for _, m := range []int{1, 2, 3} {
		mode = m
		last = fetchExperiments(context.Background(), client, up.URL, last)
		if !last.Available || !last.Stale || last.UpdatedAt != updated || string(last.Data) != original || strings.Contains(last.Error, "private") {
			t.Fatalf("lost last success %+v", last)
		}
	}
	last = fetchExperiments(context.Background(), client, "", last)
	if !last.Stale || last.Error != "upstream disabled" {
		t.Fatal(last)
	}
}

func TestTmuxFIFOIsRejectedWithoutBlocking(t *testing.T) {
	c := defaults()
	c.TmuxSnapshot = filepath.Join(t.TempDir(), "fifo")
	if e := syscall.Mkfifo(c.TmuxSnapshot, 0600); e != nil {
		t.Fatal(e)
	}
	cache := newCache()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); tmuxLoop(ctx, c, cache) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("FIFO blocked collector shutdown")
		}
	}()
	waitFor(t, func() bool { return strings.Contains(string(cache.get("tmux")), "tmux snapshot unavailable") })
}
