package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestApplyUsageSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.json")
	now := time.Unix(1795000000, 0)
	doc := `{"updated_at":1794999900,"providers":[
	 {"provider":"codex","name":"Codex","plan":"plus","windows":[{"label":"Session","window_minutes":300,"used_percent":34,"resets_at":1795010000},{"label":"Weekly","window_minutes":10080,"used_percent":78,"resets_at":1795200000}]},
	 {"provider":"claude","name":"Claude Code","windows":[{"label":"Session","window_minutes":300,"used_percent":27,"resets_at":null}]},
	 {"provider":"antigravity","name":"agy","windows":[{"label":"Gemini Models","window_minutes":10080,"used_percent":29.4,"resets_at":1795100000},{"label":"Claude and GPT","window_minutes":300,"used_percent":0,"resets_at":null}]},
	 {"provider":"other","windows":[{"label":"x","window_minutes":60,"used_percent":1}]}]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	s := unavailableUsage("Codex rollout unavailable")
	applyUsageSnapshot(path, 900, &s, now)
	if !s.Available || s.Stale {
		t.Fatalf("snapshot status = %+v", s.Status)
	}
	if !s.Codex.Available || s.Codex.FiveHour == nil || s.Codex.FiveHour.UsedPercent != 34 || s.Codex.Weekly.UsedPercent != 78 || s.Codex.Plan != "plus" {
		t.Fatalf("codex = %+v", s.Codex)
	}
	if !s.Claude.Available || s.Claude.FiveHour == nil || s.Claude.Weekly != nil || len(s.Claude.Windows) != 1 {
		t.Fatalf("claude = %+v", s.Claude)
	}
	if !s.Agy.Available || s.Agy.Weekly == nil || s.Agy.Weekly.UsedPercent != 29.4 || s.Agy.Windows[1].Label != "Claude and GPT" {
		t.Fatalf("agy = %+v", s.Agy)
	}

	stale := unavailableUsage("x")
	applyUsageSnapshot(path, 30, &stale, now)
	if !stale.Claude.Stale {
		t.Fatalf("expected stale claude usage")
	}

	missing := unavailableUsage("x")
	applyUsageSnapshot(filepath.Join(dir, "missing.json"), 900, &missing, now)
	if missing.Claude.Available {
		t.Fatalf("missing snapshot must leave claude unavailable")
	}
}

func TestUsageSnapshotV3(t *testing.T) {
	s := unavailableUsage("no rollout")
	applyUsageSnapshot("samples/usage-snapshot.json", 900, &s, time.Unix(1795058300, 0))
	if s.Agy.FiveHour == nil || s.Agy.FiveHour.UsedPercent != 74.5 || s.Agy.Weekly == nil || s.Agy.Weekly.UsedPercent != 46.1 ||
		len(s.Agy.Windows) != 5 || s.Claude.Weekly == nil || s.Claude.Weekly.UsedPercent != 90 ||
		s.Claude.Windows[2].Extra == nil || !*s.Claude.Windows[2].Extra {
		t.Fatalf("incorrect window mapping: %+v", s)
	}
	if string(s.Codex.ResetCredits) != `{"available": 3, "next_expires_at": 1796066633}` ||
		len(s.Codex.Credits) == 0 || len(s.Codex.ExtraUsage) == 0 || len(s.Codex.Pace) == 0 {
		t.Fatalf("missing pass-through fields: %+v", s.Codex)
	}
	path := filepath.Join(t.TempDir(), "usage.json")
	writeTest(t, path, `{"updated_at":1795058291,"providers":[{"provider":"agy","windows":[{"label":"Gemini Models","window_minutes":10080,"used_percent":7},{"label":"Claude/GPT weekly","window_minutes":10080,"used_percent":4,"extra":true},{"label":"Gemini weekly","window_minutes":10080,"used_percent":0,"extra":true,"new_field":23}]},{"provider":"codex","windows":[],"reset_credits":{"available":0}}]}`)
	s = unavailableUsage("no rollout")
	applyUsageSnapshot(path, 900, &s, time.Unix(1795058300, 0))
	if s.Agy.Weekly == nil || s.Agy.Weekly.UsedPercent != 0 || !s.Codex.Available || string(s.Codex.ResetCredits) != `{"available":0}` {
		t.Fatalf("incorrect pass-through or mapping: %+v", s)
	}
	data, err := s.Agy.MarshalJSON()
	if err != nil || !strings.Contains(string(data), `"new_field":23`) {
		t.Fatal(string(data), err)
	}
	data, err = s.Codex.MarshalJSON()
	if err != nil || !strings.Contains(string(data), `"windows":[]`) {
		t.Fatal(string(data), err)
	}
}
