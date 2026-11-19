package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const usageEvent = `{"type":"event_msg","payload":{"type":"token_count","info":{"private":"private-message"},"rate_limits" : {"limit_id":"codex","primary":{"used_percent":0.0,"window_minutes":300,"resets_at":1795016400},"secondary":{"used_percent":71.0,"window_minutes":10080,"resets_at":1795516400},"credits":{"private":"private-credit } { \" \\ ","nested":{"other":true}}}}}` + "\n"

func TestUsageCachedFromLatestRollout(t *testing.T) {
	root := t.TempDir()
	latest := filepath.Join(root, "2026/11/17/rollout-latest-mtime.jsonl")
	older := filepath.Join(root, "2026/11/18/rollout-older-mtime.jsonl")
	writeTest(t, latest, strings.Replace(usageEvent, "71.0", "23.0", 1)+usageEvent+
		`{"rate_limits":null,"prompt":"private-escaped \"rate_limits\":{hello}"}`+"\n"+
		`{"prefix\"rate_limits":{"limit_id":"codex","primary":{"used_percent":99,"window_minutes":300}}}`+"\n"+
		`{"payload":{"rate_limits":{"primary":`)
	writeTest(t, older, strings.Replace(usageEvent, "71.0", "17.0", 1))
	// Select by precise mtime even when both files are outside the session list's age filter.
	old := time.Unix(time.Now().Add(-48*time.Hour).Unix(), 0)
	for path, mtime := range map[string]time.Time{latest: old.Add(500 * time.Millisecond), older: old} {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	c := defaults()
	c.CodexRoot = root
	c.ClaudeRoot = filepath.Join(root, "claude-fixture")
	c.AgyRoot = filepath.Join(root, "agy-fixture")
	c.ProcRoot = filepath.Join(root, "proc-fixture")
	c.MetadataSeconds = 3600
	cache := newCache()
	initial := string(cache.get("usage"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		agentsLoop(ctx, c, cache)
	}()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(time.Second)
	for string(cache.get("usage")) == initial && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	// The next HTTP request must still return the cached sample.
	if err := os.Remove(latest); err != nil {
		t.Fatal(err)
	}
	h := handler(cache, c)
	usage := httptest.NewRecorder()
	h.ServeHTTP(usage, httptest.NewRequest("GET", "/api/usage", nil))
	var s UsageSnapshot
	if err := json.Unmarshal(usage.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if usage.Code != 200 || !s.Available || !s.Codex.Available || s.Claude.Available || s.Agy.Available || s.Claude.Error == "" || s.Agy.Error == "" {
		t.Fatal(usage.Body.String())
	}
	if w := s.Codex.FiveHour; w == nil || w.UsedPercent != 0 || w.ResetsAt == nil || *w.ResetsAt != 1795016400 {
		t.Fatal(usage.Body.String())
	}
	if w := s.Codex.Weekly; w == nil || w.UsedPercent != 71 || w.ResetsAt == nil || *w.ResetsAt != 1795516400 {
		t.Fatal(usage.Body.String())
	}
	for _, private := range []string{"private-", "credits", "limit_id", "rollout-"} {
		if strings.Contains(usage.Body.String(), private) {
			t.Fatal("unexpected rollout content in usage response")
		}
	}
	all := httptest.NewRecorder()
	h.ServeHTTP(all, httptest.NewRequest("GET", "/api/all", nil))
	var aggregate map[string]json.RawMessage
	if err := json.Unmarshal(all.Body.Bytes(), &aggregate); err != nil || all.Code != 200 || string(aggregate["usage"]) != usage.Body.String() {
		t.Fatalf("missing cached usage from aggregate: %v", err)
	}
}

func TestUsageReadsOnlyTailOfLatestRollout(t *testing.T) {
	root := t.TempDir()
	latest := "2026/11/19/rollout-large.jsonl"
	older := filepath.Join(root, "2026/11/18/rollout-older.jsonl")
	writeTest(t, older, usageEvent)
	writeTest(t, filepath.Join(root, latest), usageEvent+strings.Repeat("{}\n", rolloutTailBytes/3+1))
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(older, old, old); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	scan, err := scanSessions(root, "codex", now, 86400, 100)
	if err != nil || scan.latestPath != latest {
		t.Fatal(scan, err)
	}
	tail, err := readRolloutTail(root, scan.latestPath)
	if err != nil || len(tail) != rolloutTailBytes {
		t.Fatalf("read %d bytes: %v", len(tail), err)
	}
	if s := sampleUsage(root, scan.latestPath, now); s.Available || s.Codex.Available {
		t.Fatal("usage outside the latest rollout tail was returned")
	}
}

func TestUsageRejectsSymlinkAndInvalidObject(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "external.jsonl")
	writeTest(t, path, usageEvent)
	if err := os.Symlink(path, filepath.Join(root, "rollout-linked.jsonl")); err != nil {
		t.Fatal(err)
	}
	if s := sampleUsage(root, "rollout-linked.jsonl", time.Now()); s.Available {
		t.Fatal("read a symlink")
	}
	const name = "rollout-invalid.jsonl"
	writeTest(t, filepath.Join(root, name), usageEvent+`{"rate_limits":{"primary":{"used_percent":"private-value","window_minutes":300}}}`+"\n")
	s := sampleUsage(root, name, time.Now())
	if s.Available || strings.Contains(s.Error, "private-value") {
		t.Fatal("invalid data was accepted or exposed")
	}
}
