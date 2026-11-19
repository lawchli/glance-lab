package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentSamples(t *testing.T) {
	var rows []struct {
		PID   int      `json:"pid"`
		Args  []string `json:"argv_redacted"`
		CWD   string   `json:"cwd"`
		Start int64    `json:"start_epoch"`
	}
	if e := json.Unmarshal([]byte(fixture(t, "agent-processes.json")), &rows); e != nil {
		t.Fatal(e)
	}
	if len(rows) != 4 {
		t.Fatal("sample changed")
	}
	for i, row := range rows {
		p, ok := identifyAgent(row.PID, "", row.Args, row.CWD, row.Start, time.Unix(1795017000, 0))
		if !ok || p.Kind != "claude" || p.StartedAt != row.Start || p.Elapsed != 1795017000-row.Start {
			t.Fatalf("%+v", p)
		}
		if i == 0 && p.Mode != "rc" {
			t.Fatal(p)
		}
		if i > 0 && (p.Mode != "print" || p.Model == nil || p.SessionID == nil || !strings.HasPrefix(*p.SessionID, "cse_")) {
			t.Fatal(p)
		}
		b, _ := json.Marshal(p)
		if strings.Contains(string(b), "redacted") || strings.Contains(string(b), "argv") || strings.Contains(string(b), "sdk-url") {
			t.Fatal("command leaked")
		}
	}
}
func TestAgentRecognition(t *testing.T) {
	cases := []struct {
		exe                   string
		args                  []string
		kind, mode, model, id string
	}{{"/home/user/.local/bin/agy", []string{"agy", "--print", "PRIVATE PROMPT", "--model=gemini-4-argon-high"}, "agy", "print", "gemini-4-argon-high", ""}, {"/home/user/.codex/packages/v1/codex", []string{"codex", "exec", "PRIVATE PROMPT", "-m", "gpt-6"}, "codex", "exec", "gpt-6", ""}, {"", []string{"claude", "--sdk-url=https://api.anthropic.com/v1/code/sessions/cse_123"}, "claude", "interactive", "", "cse_123"}, {"", []string{"agy", "-p", "PRIVATE PROMPT", "--model", "bad model with secret"}, "agy", "print", "", ""}, {"/usr/bin/node", []string{"node", "claude", "--model", "fake"}, "", "", "", ""}}
	for _, c := range cases {
		p, ok := identifyAgent(4, c.exe, c.args, "/tmp", 100, time.Unix(120, 0))
		if ok != (c.kind != "") || p.Kind != c.kind || p.Mode != c.mode {
			t.Fatalf("%+v", p)
		}
		if c.model != "" && (p.Model == nil || *p.Model != c.model) {
			t.Fatal(p)
		}
		if c.model == "" && p.Model != nil {
			t.Fatal("unvalidated model")
		}
		if c.id != "" && (p.SessionID == nil || *p.SessionID != c.id) {
			t.Fatal(p)
		}
		b, _ := json.Marshal(p)
		if strings.Contains(string(b), "PRIVATE PROMPT") {
			t.Fatal("prompt leaked")
		}
	}
}
func fakeProcessStat(ticks uint64) string {
	f := make([]string, 20)
	for i := range f {
		f[i] = "0"
	}
	f[0] = "S"
	f[19] = fmt.Sprint(ticks)
	return "123 (name with ) spaces) " + strings.Join(f, " ")
}
func TestProcProcessFixture(t *testing.T) {
	root := t.TempDir()
	writeTest(t, filepath.Join(root, "stat"), fixture(t, "proc-stat.txt"))
	dir := filepath.Join(root, "123")
	writeTest(t, filepath.Join(dir, "stat"), fakeProcessStat(1000))
	writeTest(t, filepath.Join(dir, "cmdline"), "/home/user/.local/bin/agy\x00--print\x00"+strings.Repeat("private prompt ", 1000)+"\x00--model\x00gemini-4-argon-high\x00")
	if e := os.Symlink("/work", filepath.Join(dir, "cwd")); e != nil {
		t.Fatal(e)
	}
	writeTest(t, filepath.Join(root, "124", "cmdline"), "sleep\x00100\x00")
	writeTest(t, filepath.Join(root, "125", "stat"), fakeProcessStat(1000))
	writeTest(t, filepath.Join(root, "125", "cmdline"), "/home/user/.local/share/claude/versions/2.1.325\x00--print\x00--sdk-url\x00https://api.anthropic.com/v1/code/sessions/cse_abc123\x00")
	writeTest(t, filepath.Join(root, "126", "stat"), fakeProcessStat(1000))
	writeTest(t, filepath.Join(root, "126", "cmdline"), "/home/user/.codex/packages/v1/codex\x00exec\x00")
	items, e := scanProcesses(root, time.Unix(1794921900, 0))
	if e != nil || len(items) != 3 || items[0].StartedAt != 1794921883 || items[0].Elapsed != 17 || items[0].Model == nil || items[0].CWD == nil || *items[0].CWD != "/work" {
		t.Fatalf("%+v %v", items, e)
	}
	claude, codex := items[1], items[2]
	if claude.Kind != "claude" || claude.Mode != "print" || claude.SessionID == nil || *claude.SessionID != "cse_abc123" || codex.Kind != "codex" || codex.Mode != "exec" {
		t.Fatalf("unexpected cmdline identification: %+v", items)
	}
	for _, p := range []AgentProcess{claude, codex} {
		b, err := json.Marshal(p)
		if err != nil || !strings.Contains(string(b), `"cwd":null`) {
			t.Fatalf("expected null cwd: %s %v", b, err)
		}
	}
	if _, e := parseProcessStat("broken"); e == nil {
		t.Fatal("bad stat accepted")
	}
}
func TestSessionMetadataOnly(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	files := map[string][]string{"claude": {"project/session.jsonl", "project/session/subagents/agent-child.jsonl"}, "codex": {"2026/11/19/rollout-2026-11-19T00-00-00-01234567-89ab-7cde-8f01-23456789abcd.jsonl"}, "agy": {"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d.db"}}
	for kind, paths := range files {
		dir := filepath.Join(root, kind)
		for _, name := range paths {
			p := filepath.Join(dir, name)
			writeTest(t, p, "private content")
			if e := os.Chmod(p, 0000); e != nil {
				t.Fatal(e)
			}
		}
		writeTest(t, filepath.Join(dir, "irrelevant.json"), "private")
		if e := os.Symlink("/does-not-exist", filepath.Join(dir, "linked.jsonl")); e != nil {
			t.Fatal(e)
		}
		scan, e := scanSessions(dir, kind, now, 86400, 100)
		items := scan.items
		if e != nil || len(items) != len(paths) {
			t.Fatalf("%s %+v %v", kind, items, e)
		}
		if kind == "claude" && (items[0].ParentID != "" || items[1].ID != "agent-child" || items[1].ParentID != items[0].ID) {
			t.Fatalf("expected parent before child: %+v", items)
		}
		for _, item := range items {
			if item.Size != 15 {
				t.Fatalf("wrong metadata %+v", item)
			}
			if kind == "codex" && item.ID != "01234567-89ab-7cde-8f01-23456789abcd" {
				t.Fatal(item)
			}
		}
		scan, e = scanSessions(dir, kind, now, 86400, 1)
		if e != nil || len(scan.items) != 1 {
			t.Fatal(scan.items, e)
		}
	}
	dir := filepath.Join(root, "agy")
	old := filepath.Join(dir, "old.db")
	writeTest(t, old, "old")
	past := now.Add(-48 * time.Hour)
	if e := os.Chtimes(old, past, past); e != nil {
		t.Fatal(e)
	}
	scan, e := scanSessions(dir, "agy", now, 86400, 100)
	if e != nil || len(scan.items) != 1 {
		t.Fatal(scan.items, e)
	}
}

func TestSortSessionsPutsSubagentsLast(t *testing.T) {
	items := []SessionFile{
		{Kind: "claude", ID: "agent-new", ParentID: "session", ModifiedAt: 50},
		{Kind: "claude", ID: "agent-old", ParentID: "session", ModifiedAt: 40},
		{Kind: "claude", ID: "session", ModifiedAt: 10},
		{Kind: "codex", ID: "other", ModifiedAt: 20},
	}
	sortSessions(items)
	for i, id := range []string{"other", "session", "agent-new", "agent-old"} {
		if items[i].ID != id {
			t.Fatalf("unexpected session order: %+v", items)
		}
	}
}
