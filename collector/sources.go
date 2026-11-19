package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type TmuxSession struct {
	SessionName string       `json:"session_name"`
	Windows     int          `json:"windows"`
	Created     int64        `json:"created"`
	Attached    int          `json:"attached"`
	Activity    int64        `json:"activity"`
	Pane        *TmuxPane    `json:"pane,omitempty"`
	WindowList  []TmuxWindow `json:"window_list,omitempty"`
}
type TmuxSnapshot struct {
	Status
	Sessions []TmuxSession `json:"sessions"`
}

func parseTmux(r io.Reader) ([]TmuxSession, error) {
	out := []TmuxSession{}
	reader := csv.NewReader(r)
	reader.Comma = '\t'
	reader.FieldsPerRecord = 5
	for {
		f, e := reader.Read()
		if e == io.EOF {
			return out, nil
		}
		if e != nil {
			return nil, errors.New("invalid tmux TSV")
		}
		if f[0] == "session_name" && f[1] == "windows" {
			continue
		}
		w, e1 := strconv.Atoi(f[1])
		created, e2 := strconv.ParseInt(f[2], 10, 64)
		a, e3 := strconv.Atoi(f[3])
		activity, e4 := strconv.ParseInt(f[4], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || w < 0 || a < 0 || created < 0 || activity < 0 {
			return nil, errors.New("invalid tmux TSV field")
		}
		out = append(out, TmuxSession{SessionName: f[0], Windows: w, Created: created, Attached: a, Activity: activity})
	}
}
func tmuxLoop(ctx context.Context, c Config, cache *Cache) {
	periodic(ctx, time.Duration(c.SampleSeconds)*time.Second, func() {
		sampleTmux(c, cache)
	})
}

func sampleTmux(c Config, cache *Cache) {
	s := TmuxSnapshot{Status: bad("tmux snapshot unavailable"), Sessions: []TmuxSession{}}
	// A misconfigured FIFO must not block this background loop or shutdown.
	f, e := os.OpenFile(c.TmuxSnapshot, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if e == nil {
		defer f.Close()
		info, e := f.Stat()
		if e == nil && info.Mode().IsRegular() && info.Size() <= 1<<20 {
			sessions, pe := parseTmux(io.LimitReader(f, 1<<20))
			if pe == nil {
				s.Sessions = sessions
				s.Status = good(info.ModTime())
				s.Stale = time.Since(info.ModTime()) > time.Duration(c.TmuxStaleSeconds)*time.Second
				if s.Stale {
					s.Error = "tmux snapshot too old"
				}
			} else {
				s.Error = "invalid tmux snapshot"
			}
		}
	}
	now := time.Now()
	panes := readTmuxPanes(c.TmuxPanesDir, now, c.TmuxStaleSeconds)
	layout, paneTails := readTmuxWindows(c.TmuxPanesDir, now, c.TmuxStaleSeconds)
	for name, windows := range layout {
		if _, ok := panes[name]; !ok {
			if pane, ok := activePaneTail(name, windows, paneTails); ok {
				panes[name] = pane
			}
		}
	}
	for i := range s.Sessions {
		name := s.Sessions[i].SessionName
		if pane, ok := panes[name]; ok {
			pane.Tail = lastLines(pane.Tail, c.TailLines)
			s.Sessions[i].Pane = &pane
		}
		s.Sessions[i].WindowList = layout[name]
	}
	cache.publishTmux(s, panes, paneTails)
}

type Run struct {
	Name             string `json:"name"`
	ModifiedAt       int64  `json:"modified_at"`
	EventFiles       int    `json:"event_files"`
	TotalSize        int64  `json:"total_size"`
	ScalarsAvailable bool   `json:"scalars_available"`
}
type TensorboardSnapshot struct {
	Status
	Runs []Run `json:"runs"`
}

func scanRuns(root string) ([]Run, error) {
	byName := map[string]*Run{}
	e := filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasPrefix(d.Name(), "events.out.tfevents.") {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, e := filepath.Rel(root, filepath.Dir(path))
		if e != nil {
			return e
		}
		name := filepath.ToSlash(rel)
		r := byName[name]
		if r == nil {
			r = &Run{Name: name}
			byName[name] = r
		}
		r.ModifiedAt = max(r.ModifiedAt, info.ModTime().Unix())
		r.EventFiles++
		r.TotalSize += info.Size()
		return nil
	})
	out := []Run{}
	for _, r := range byName {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ModifiedAt == out[j].ModifiedAt {
			return out[i].Name < out[j].Name
		}
		return out[i].ModifiedAt > out[j].ModifiedAt
	})
	return out, e
}
func tensorboardLoop(ctx context.Context, c Config, cache *Cache) {
	names := map[string]bool{}
	for _, source := range configuredTraining(c) {
		if source.Type == "tensorboard" && filepath.Clean(source.Root) == filepath.Clean(c.TensorboardRoot) {
			names[source.Name] = true
		}
	}
	periodic(ctx, time.Duration(c.MetadataSeconds)*time.Second, func() {
		runs, e := scanRuns(c.TensorboardRoot)
		cache.mu.RLock()
		trainingRuns := cache.training.Runs
		cache.mu.RUnlock()
		scalars := map[string]bool{}
		for _, r := range trainingRuns {
			if names[r.Source] && len(r.Tags) > 0 {
				scalars[r.Run] = true
			}
		}
		for i := range runs {
			runs[i].ScalarsAvailable = scalars[runs[i].Name]
		}
		s := TensorboardSnapshot{Status: good(time.Now()), Runs: runs}
		if e != nil {
			s.Status = bad("event metadata scan unavailable or incomplete")
		}
		cache.put("tensorboard", s)
	})
}

type ExperimentsSnapshot struct {
	Status
	AttemptedAt int64           `json:"attempted_at"`
	Data        json.RawMessage `json:"data"`
}

func fetchExperiments(ctx context.Context, client *http.Client, url string, last ExperimentsSnapshot) ExperimentsSnapshot {
	last.AttemptedAt = time.Now().Unix()
	last.Stale = true
	last.Error = "upstream request failed"
	if url == "" {
		last.Error = "upstream disabled"
		return last
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if e != nil {
		return last
	}
	resp, e := client.Do(req)
	if e != nil {
		return last
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		last.Error = "upstream returned non-200 status"
		return last
	}
	body, e := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if e != nil || len(body) > 4<<20 || !json.Valid(body) {
		last.Error = "upstream response is not valid bounded JSON"
		return last
	}
	last.Status = good(time.Now())
	last.Data = body
	return last
}
func experimentsLoop(ctx context.Context, c Config, cache *Cache) {
	client := &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	last := ExperimentsSnapshot{Status: bad("waiting for upstream"), Data: json.RawMessage("null")}
	periodic(ctx, time.Duration(c.ExperimentsSeconds)*time.Second, func() { last = fetchExperiments(ctx, client, c.ExperimentsURL, last); cache.put("experiments", last) })
}
