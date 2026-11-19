package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

func handler(cache *Cache, c Config) http.Handler {
	mux := http.NewServeMux()
	addTrainingRoutes(mux, cache)
	for _, key := range []string{"gpu", "system", "tmux", "agents", "logs", "usage", "experiments", "tensorboard", "all"} {
		mux.HandleFunc("GET /api/"+key, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(cache.get(key))
		})
	}
	mux.HandleFunc("GET /api/tmux/{session}/tail", func(w http.ResponseWriter, r *http.Request) {
		n, ok := requestLines(w, r, c.TailLines)
		if !ok {
			return
		}
		name := r.PathValue("session")
		target := r.URL.Query().Get("pane")
		var pane TmuxPane
		var found bool
		if target != "" {
			win, idx, ok := validPaneTarget(target)
			if !ok {
				writeJSON(w, http.StatusBadRequest, apiError{"pane must look like 1.0"})
				return
			}
			cache.mu.RLock()
			pane, found = cache.paneTails[paneKey(name, win, idx)]
			cache.mu.RUnlock()
		} else {
			cache.mu.RLock()
			pane, found = cache.tmuxPanes[name]
			cache.mu.RUnlock()
		}
		if !found {
			writeJSON(w, http.StatusNotFound, apiError{"tmux pane snapshot unavailable"})
			return
		}
		pane.Tail = lastLines(pane.Tail, n)
		writeJSON(w, http.StatusOK, struct {
			SessionName string `json:"session_name"`
			Pane        string `json:"pane,omitempty"`
			TmuxPane
		}{name, target, pane})
	})
	mux.HandleFunc("GET /api/logs/{name}/tail", func(w http.ResponseWriter, r *http.Request) {
		n, ok := requestLines(w, r, c.TailLines)
		if !ok {
			return
		}
		cache.mu.RLock()
		file, found := cache.logFiles[r.PathValue("name")]
		cache.mu.RUnlock()
		if !found {
			writeJSON(w, http.StatusNotFound, apiError{"unknown log"})
			return
		}
		file.Tail = lastLines(file.Tail, n)
		writeJSON(w, http.StatusOK, file)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		cache.mu.RLock()
		gpu, system := cache.metrics["gpu"], cache.metrics["system"]
		cache.mu.RUnlock()
		for _, value := range []string{gpu, system} {
			_, _ = w.Write([]byte(value))
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		allowed := false
		for _, o := range c.AllowedOrigins {
			if o == origin && o != "" {
				allowed = true
				w.Header().Set("Access-Control-Allow-Origin", o)
				w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type")
				break
			}
		}
		if r.Method == "OPTIONS" {
			if !allowed {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type apiError struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

func requestLines(w http.ResponseWriter, r *http.Request, fallback int) (int, bool) {
	value := r.URL.Query().Get("lines")
	if value == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		writeJSON(w, http.StatusBadRequest, apiError{"lines must be a positive integer"})
		return 0, false
	}
	return min(n, maxTailLines), true
}
func promLabel(s string) string {
	r := strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\"", "\\\"")
	return `"` + r.Replace(s) + `"`
}
func gauge(b *strings.Builder, name, help, labels string, value float64) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s gauge\n%s%s %s\n", name, help, name, name, labels, strconv.FormatFloat(value, 'g', -1, 64))
}

// Families with repeated labels use a single TYPE/HELP declaration.
func sample(b *strings.Builder, name, labels string, v *float64) {
	if v != nil {
		fmt.Fprintf(b, "%s%s %s\n", name, labels, strconv.FormatFloat(*v, 'g', -1, 64))
	}
}
func gpuMetrics(s GPUSnapshot) string {
	var b strings.Builder
	v := float64(0)
	if s.Available && !s.Stale {
		v = 1
	}
	gauge(&b, "glance_lab_gpu_available", "GPU stream availability.", "", v)
	if v == 0 {
		return b.String()
	}
	families := []struct {
		name, help string
		value      func(GPU) *float64
	}{{"utilization_percent", "GPU utilization percent.", func(g GPU) *float64 { return g.Utilization.GPU }}, {"memory_utilization_percent", "GPU memory controller utilization percent.", func(g GPU) *float64 { return g.Utilization.Memory }}, {"memory_used_bytes", "GPU used memory bytes.", func(g GPU) *float64 { return g.Memory.Used }}, {"memory_total_bytes", "GPU total memory bytes.", func(g GPU) *float64 { return g.Memory.Total }}, {"power_watts", "GPU power watts.", func(g GPU) *float64 { return g.Power.Draw }}, {"power_limit_watts", "GPU power limit watts.", func(g GPU) *float64 { return g.Power.Limit }}, {"temperature_celsius", "GPU temperature Celsius.", func(g GPU) *float64 { return g.Temperature }}, {"fan_percent", "GPU fan percent.", func(g GPU) *float64 { return g.Fan }}}
	for _, f := range families {
		name := "glance_lab_gpu_" + f.name
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, f.help, name)
		for _, g := range s.GPUs {
			labels := "{index=" + promLabel(strconv.Itoa(g.Index)) + ",uuid=" + promLabel(g.UUID) + ",name=" + promLabel(g.Name) + "}"
			sample(&b, name, labels, f.value(g))
		}
	}
	return b.String()
}
func systemMetrics(s SystemSnapshot) string {
	var b strings.Builder
	v := float64(0)
	if s.Available {
		v = 1
	}
	gauge(&b, "glance_lab_system_available", "System sampling availability.", "", v)
	if s.Available {
		fmt.Fprintln(&b, "# HELP glance_lab_cpu_usage_percent CPU busy percent.\n# TYPE glance_lab_cpu_usage_percent gauge")
		sample(&b, "glance_lab_cpu_usage_percent", `{cpu="total"}`, s.CPU.Usage)
		for k, p := range s.CPU.Cores {
			sample(&b, "glance_lab_cpu_usage_percent", "{cpu="+promLabel(k)+"}", p)
		}
		gauge(&b, "glance_lab_memory_total_bytes", "Total memory bytes.", "", float64(s.Memory.Total))
		gauge(&b, "glance_lab_memory_used_bytes", "Used memory bytes.", "", float64(s.Memory.Used))
		gauge(&b, "glance_lab_memory_available_bytes", "Available memory bytes.", "", float64(s.Memory.Available))
	}
	for _, f := range []struct {
		name  string
		value func(Disk) uint64
	}{{"total", func(d Disk) uint64 { return d.Total }}, {"used", func(d Disk) uint64 { return d.Used }}, {"available", func(d Disk) uint64 { return d.AvailableBytes }}} {
		name := "glance_lab_disk_" + f.name + "_bytes"
		fmt.Fprintf(&b, "# HELP %s Disk %s bytes.\n# TYPE %s gauge\n", name, f.name, name)
		for _, d := range s.Disks {
			if d.Available {
				v := float64(f.value(d))
				sample(&b, name, "{path="+promLabel(d.Path)+",filesystem="+promLabel(d.Filesystem)+"}", &v)
			}
		}
	}
	return b.String()
}
