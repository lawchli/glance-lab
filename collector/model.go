package main

import (
	"encoding/json"
	"sync"
	"time"
)

type Status struct {
	Available bool   `json:"available"`
	Stale     bool   `json:"stale"`
	UpdatedAt int64  `json:"updated_at"`
	Error     string `json:"error,omitempty"`
}

func good(now time.Time) Status { return Status{Available: true, UpdatedAt: now.Unix()} }
func bad(message string) Status { return Status{Stale: true, Error: message} }

type Ring[T any] struct {
	values []T
	next   int
	full   bool
}

func newRing[T any](n int) *Ring[T] { return &Ring[T]{values: make([]T, n)} }
func (r *Ring[T]) add(v T) {
	r.values[r.next] = v
	r.next = (r.next + 1) % len(r.values)
	if r.next == 0 {
		r.full = true
	}
}
func (r *Ring[T]) list() []T {
	out := make([]T, 0, len(r.values))
	if r.full {
		out = append(out, r.values[r.next:]...)
	}
	return append(out, r.values[:r.next]...)
}

func recentPoints[T any](points []T, cutoff int64, timestamp func(T) int64) []T {
	out := points[:0]
	for _, p := range points {
		if timestamp(p) > cutoff {
			out = append(out, p)
		}
	}
	return out
}

type Cache struct {
	mu        sync.RWMutex
	data      map[string]json.RawMessage
	metrics   map[string]string
	tmuxPanes map[string]TmuxPane
	paneTails map[string]TmuxPane // by paneKey
	logFiles  map[string]LogFile
	training  TrainingSnapshot
	series    map[trainingSeriesKey][]TrainingPoint
}

func newCache() *Cache {
	c := &Cache{data: map[string]json.RawMessage{}, metrics: map[string]string{}}
	for _, k := range []string{"gpu", "system", "tmux", "agents", "experiments", "tensorboard", "logs"} {
		c.put(k, bad("waiting for first sample"))
	}
	c.put("usage", unavailableUsage("waiting for first sample"))
	c.publishTraining(TrainingSnapshot{Status: bad("waiting for first sample"), Sources: []TrainingSource{}, Runs: []TrainingRun{}}, nil)
	return c
}

func (c *Cache) publishTraining(s TrainingSnapshot, series map[trainingSeriesKey][]TrainingPoint) {
	b, _ := json.Marshal(s)
	c.mu.Lock()
	c.training, c.series, c.data["training"] = s, series, b
	c.mu.Unlock()
}

func (c *Cache) publishTmux(s TmuxSnapshot, panes, paneTails map[string]TmuxPane) {
	b, _ := json.Marshal(s)
	c.mu.Lock()
	c.data["tmux"], c.tmuxPanes, c.paneTails = b, panes, paneTails
	c.mu.Unlock()
}

func (c *Cache) publishLogs(s LogsSnapshot, files map[string]LogFile) {
	b, _ := json.Marshal(s)
	c.mu.Lock()
	c.data["logs"], c.logFiles = b, files
	c.mu.Unlock()
}
func (c *Cache) put(k string, v any) {
	b, e := json.Marshal(v)
	if e != nil {
		return
	}
	c.mu.Lock()
	c.data[k] = b
	c.mu.Unlock()
}
func (c *Cache) metric(k, v string) { c.mu.Lock(); c.metrics[k] = v; c.mu.Unlock() }
func (c *Cache) get(k string) []byte {
	c.mu.RLock()
	if k == "all" {
		snapshot := make(map[string]json.RawMessage, len(c.data))
		for name, value := range c.data {
			snapshot[name] = value
		}
		c.mu.RUnlock()
		b, _ := json.Marshal(snapshot)
		return b
	}
	value := c.data[k]
	c.mu.RUnlock()
	return value
}
