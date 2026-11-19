package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestActivityFixtures(t *testing.T) {
	for kind, name := range map[string]string{"claude": "claude-session-tail.jsonl", "codex": "codex-rollout-tail.jsonl"} {
		events := parseAgentEvents(kind, []byte(fixture(t, filepath.Join("transcripts", name))))
		if len(events) != 5 {
			t.Fatal(kind, events)
		}
		for _, e := range events {
			if e.Time == 0 || e.Type == "" || strings.ContainsAny(e.Preview, "\r\n") || utf8.RuneCountInString(e.Preview) > maxPreviewRunes {
				t.Fatalf("%s invalid event: %+v", kind, e)
			}
		}
		if kind == "claude" && (events[0].Tool != "Bash" || events[1].Tool != "Bash" || events[1].Preview != "Tool result" || events[4].Tool != "Bash") {
			t.Fatal(events)
		}
		if kind == "codex" && (events[0].Type != "item_completed" || events[1].Role != "assistant" || events[4].Type != "task_complete") {
			t.Fatal(events)
		}
	}
}

func TestActivityPrivacy(t *testing.T) {
	const prefix = `{"timestamp":"2026-11-19T03:00:00Z",`
	fixture := prefix + `"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"call1","input":"command completely hidden"}}` + "\n" +
		prefix + `"type":"response_item","payload":{"type":"custom_tool_call_output","output":"tool output completely hidden","call_id":"call1"}}` + "\n" +
		prefix + `"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"next\n sk-secret ghp_testtoken gho_testtoken 123456789abcdef0123456789abcdef0 API_KEY=shortkey ` + strings.Repeat("界", 155) + `"}]}} ` + "\n" +
		`{"timestamp":"interrupted`
	events := parseAgentEvents("codex", []byte(fixture))
	if len(events) != 3 || events[0].Tool != "exec" || events[1].Tool != "exec" || events[1].Preview != "Tool result" ||
		utf8.RuneCountInString(events[2].Preview) != 160 || !strings.HasPrefix(events[2].Preview, "next … … … … … ") {
		t.Fatal(events)
	}
	data, _ := json.Marshal(events)
	for _, private := range []string{"sk-secret", "ghp_testtoken", "gho_testtoken", "shortkey", "123456789abcdef0123456789abcdef0", "completely hidden"} {
		if strings.Contains(string(data), private) {
			t.Errorf("preview leaked %q", private)
		}
	}
}

func TestActivityRecentSessionsBoundaries(t *testing.T) {
	root := t.TempDir()
	c := defaults()
	c.ClaudeRoot, c.CodexRoot, c.AgyRoot = root, root, root
	now := time.Now()
	text := `{"type":"assistant","timestamp":"2026-11-19T03:00:00Z","message":{"role":"assistant","content":"ready"}}`
	for _, path := range []string{"project/main.jsonl", "project/main/subagents/agent-sub.jsonl", "project/old.jsonl", "agy.db"} {
		writeTest(t, filepath.Join(root, path), strings.Repeat("X", activityTailBytes+100)+"\n"+text)
	}
	old := now.Add(-11 * time.Minute)
	if err := os.Chtimes(filepath.Join(root, "project/old.jsonl"), old, old); err != nil {
		t.Fatal(err)
	}
	claude, err := scanSessions(root, "claude", now, 86400, 10)
	if err != nil {
		t.Fatal(err)
	}
	agy, err := scanSessions(root, "agy", now, 86400, 10)
	if err != nil {
		t.Fatal(err)
	}
	sessions := append(claude.items, agy.items...)
	addAgentActivity(sessions, c, now)
	if len(sessions) != 4 {
		t.Fatal(sessions)
	}
	for _, s := range sessions {
		want := s.ID == "main" || s.ID == "agent-sub"
		got := len(s.RecentEvents) == 1 && s.RecentEvents[0].Preview == "ready"
		if got != want {
			t.Fatalf("%+v", s)
		}
	}
}
