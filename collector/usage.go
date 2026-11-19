package main

import (
	"bytes"
	"encoding/json"
	"os"
	"time"
)

const rolloutTailBytes = 256 << 10

type UsageWindow struct {
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    *int64  `json:"resets_at"`
}

type UsageProvider struct {
	Status
	Name     string            `json:"name,omitempty"`
	Plan     string            `json:"plan,omitempty"`
	Source   string            `json:"source,omitempty"`
	FiveHour *UsageWindow      `json:"five_hour,omitempty"`
	Weekly   *UsageWindow      `json:"weekly,omitempty"`
	Windows  []UsageWindowInfo `json:"windows,omitempty"`
	UsageDetails
	windowsJSON json.RawMessage
}

func (p UsageProvider) MarshalJSON() ([]byte, error) {
	type fields UsageProvider
	if p.windowsJSON == nil {
		return json.Marshal(fields(p))
	}
	return json.Marshal(struct {
		fields
		Windows json.RawMessage `json:"windows"`
	}{fields(p), p.windowsJSON})
}

type UsageDetails struct {
	ResetCredits json.RawMessage `json:"reset_credits,omitempty"`
	Credits      json.RawMessage `json:"credits,omitempty"`
	ExtraUsage   json.RawMessage `json:"extra_usage,omitempty"`
	Pace         json.RawMessage `json:"pace,omitempty"`
}

// UsageWindowInfo is one rate-limit window as reported by codexbar, with its own label.
type UsageWindowInfo struct {
	Label         string  `json:"label"`
	WindowMinutes int     `json:"window_minutes"`
	UsedPercent   float64 `json:"used_percent"`
	ResetsAt      *int64  `json:"resets_at"`
	Extra         *bool   `json:"extra,omitempty"`
}

type UsageSnapshot struct {
	Status
	Codex  UsageProvider `json:"codex"`
	Claude UsageProvider `json:"claude"`
	Agy    UsageProvider `json:"agy"`
}

func unavailableUsage(codexError string) UsageSnapshot {
	status := bad(codexError)
	unsupported := UsageProvider{Status: bad("no local usage source")}
	return UsageSnapshot{Status: status, Codex: UsageProvider{Status: status}, Claude: unsupported, Agy: unsupported}
}

func readRolloutTail(rootPath, latest string) ([]byte, error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Keep the lookup inside the sessions root and reject a replaced symlink or FIFO.
	f, info, err := openRegular(root, latest)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size := min(info.Size(), rolloutTailBytes)
	tail := make([]byte, size)
	_, err = f.ReadAt(tail, info.Size()-size)
	return tail, err
}

// Rollouts are JSONL. Locate the last complete object without decoding its event.
func lastRateLimitsObject(tail []byte) []byte {
	key := []byte(`"rate_limits"`)
	objectEnd := len(tail)
	for end := len(tail); end > 0; {
		start := bytes.LastIndex(tail[:end], key)
		if start < 0 {
			break
		}
		end = start
		escaped := false
		for i := start - 1; i >= 0 && tail[i] == '\\'; i-- {
			escaped = !escaped
		}
		if escaped {
			continue
		}
		value := bytes.TrimLeft(tail[start+len(key):objectEnd], " \t\r")
		if len(value) == 0 || value[0] != ':' {
			continue
		}
		value = bytes.TrimLeft(value[1:], " \t\r")
		if len(value) == 0 || value[0] != '{' {
			continue
		}
		if object := completeLineObject(value); object != nil {
			return object
		}
		objectEnd = start
	}
	return nil
}

func completeLineObject(value []byte) []byte {
	depth := 0
	inString, escaped := false, false
	for i, c := range value {
		if c == '\n' {
			return nil
		}
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return value[:i+1]
			}
		}
	}
	return nil
}

type rolloutWindow struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowMinutes int      `json:"window_minutes"`
	ResetsAt      *int64   `json:"resets_at"`
}

func sampleUsage(root, latest string, now time.Time) UsageSnapshot {
	if latest == "" {
		return unavailableUsage("Codex rollout unavailable")
	}
	tail, err := readRolloutTail(root, latest)
	if err != nil {
		return unavailableUsage("Codex rollout unavailable")
	}
	object := lastRateLimitsObject(tail)
	if object == nil {
		return unavailableUsage("rate limits unavailable in latest Codex rollout tail")
	}
	var limits struct {
		LimitID   string        `json:"limit_id"`
		Primary   rolloutWindow `json:"primary"`
		Secondary rolloutWindow `json:"secondary"`
	}
	if err := json.Unmarshal(object, &limits); err != nil || (limits.LimitID != "" && limits.LimitID != "codex") {
		return unavailableUsage("Codex rate limits unavailable")
	}

	s := unavailableUsage("Codex rate limit windows unavailable")
	for _, w := range []rolloutWindow{limits.Primary, limits.Secondary} {
		if w.UsedPercent == nil || *w.UsedPercent < 0 {
			continue
		}
		window := &UsageWindow{UsedPercent: *w.UsedPercent, ResetsAt: w.ResetsAt}
		switch w.WindowMinutes {
		case 300:
			s.Codex.FiveHour = window
		case 10080:
			s.Codex.Weekly = window
		}
	}
	if s.Codex.FiveHour != nil || s.Codex.Weekly != nil {
		s.Status = good(now)
		s.Codex.Status = s.Status
	}
	return s
}
