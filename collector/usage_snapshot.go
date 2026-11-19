package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

// usageSnapshotFile is written outside the sandbox by a trusted wrapper that runs
// `codexbar usage --format json` and keeps provider names, plans and quota data.
type usageSnapshotFile struct {
	UpdatedAt int64 `json:"updated_at"`
	Providers []struct {
		Provider string          `json:"provider"`
		Name     string          `json:"name"`
		Plan     string          `json:"plan"`
		Source   string          `json:"source"`
		Windows  json.RawMessage `json:"windows"`
		UsageDetails
	} `json:"providers"`
}

func readUsageSnapshot(path string) (*usageSnapshotFile, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 256<<10 {
		return nil, errors.New("invalid usage snapshot file")
	}
	var doc usageSnapshotFile
	decoder := json.NewDecoder(io.LimitReader(f, (256<<10)+1))
	if err := decoder.Decode(&doc); err != nil {
		return nil, err
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New("invalid usage snapshot JSON")
	}
	return &doc, nil
}

// applyUsageSnapshot overlays codexbar data onto the rollout-based snapshot. Codex keeps its
// rollout values when codexbar has none; Claude and agy (codexbar's "antigravity") come only from here.
func applyUsageSnapshot(path string, staleSeconds int, s *UsageSnapshot, now time.Time) {
	if path == "" {
		return
	}
	doc, err := readUsageSnapshot(path)
	if err != nil || doc.UpdatedAt <= 0 {
		return
	}
	stale := now.Unix()-doc.UpdatedAt > int64(staleSeconds)
	for _, p := range doc.Providers {
		var target *UsageProvider
		switch p.Provider {
		case "codex":
			target = &s.Codex
		case "claude":
			target = &s.Claude
		case "antigravity", "agy":
			target = &s.Agy
		default:
			continue
		}
		next := UsageProvider{Status: Status{Available: true, Stale: stale, UpdatedAt: doc.UpdatedAt}, Name: p.Name, Plan: p.Plan, Source: snapshotSource(p.Source), windowsJSON: p.Windows, UsageDetails: p.UsageDetails}
		if p.Windows != nil {
			if err := json.Unmarshal(p.Windows, &next.Windows); err != nil {
				next.Windows = nil
			}
		}
		for _, w := range next.Windows {
			if w.UsedPercent < 0 {
				continue
			}
			label := strings.ToLower(strings.Join(strings.Fields(w.Label), " "))
			if target == &s.Agy {
				// Older snapshots used "Gemini Models" for the Gemini quota.
				if label != "gemini models" && !(w.WindowMinutes == 300 && label == "gemini 5-hour") && !(w.WindowMinutes == 10080 && label == "gemini weekly") {
					continue
				}
			} else if w.Extra != nil && *w.Extra {
				continue
			}
			window := &UsageWindow{UsedPercent: w.UsedPercent, ResetsAt: w.ResetsAt}
			switch w.WindowMinutes {
			case 300:
				if next.FiveHour == nil || (target == &s.Agy && label == "gemini 5-hour") {
					next.FiveHour = window
				}
			case 10080:
				if next.Weekly == nil || (target == &s.Agy && label == "gemini weekly") {
					next.Weekly = window
				}
			}
		}
		if len(next.Windows) == 0 && len(p.ResetCredits)+len(p.Credits)+len(p.ExtraUsage)+len(p.Pace) == 0 {
			target.windowsJSON = p.Windows
			continue
		}
		if target == &s.Codex {
			if next.FiveHour == nil {
				next.FiveHour = target.FiveHour
			}
			if next.Weekly == nil {
				next.Weekly = target.Weekly
			}
		}
		*target = next
	}
	status := bad(s.Status.Error)
	for _, p := range []*UsageProvider{&s.Codex, &s.Claude, &s.Agy} {
		if p.Available {
			status.Available = true
			status.UpdatedAt = now.Unix()
			status.Error = ""
			status.Stale = status.Stale && p.Stale
		}
	}
	s.Status = status
}

// snapshotSource names where a provider's numbers came from; the wrapper writes "agy /usage" for agy.
func snapshotSource(s string) string {
	if s == "" {
		return "codexbar"
	}
	return s
}
