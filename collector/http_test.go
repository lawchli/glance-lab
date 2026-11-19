package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCachedHTTPAndCORS(t *testing.T) {
	cache := newCache()
	c := defaults()
	c.AllowedOrigins = []string{"http://localhost:8000"}
	h := handler(cache, c)
	for _, path := range []string{"/api/gpu", "/api/system", "/api/tmux", "/api/agents", "/api/usage", "/api/experiments", "/api/tensorboard", "/api/logs", "/api/training/runs", "/api/all", "/healthz"} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != 200 || !json.Valid(r.Body.Bytes()) {
			t.Fatalf("%s %d %s", path, r.Code, r.Body.String())
		}
	}
	for _, origin := range []string{"http://localhost:8000", "https://untrusted.invalid"} {
		r := httptest.NewRecorder()
		req := httptest.NewRequest("OPTIONS", "/api/all", nil)
		req.Header.Set("Origin", origin)
		h.ServeHTTP(r, req)
		if origin == c.AllowedOrigins[0] {
			if r.Code != 204 || r.Header().Get("Access-Control-Allow-Origin") != origin {
				t.Fatal(r)
			}
		} else if r.Code != 403 || r.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal(r)
		}
	}
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("POST", "/api/all", nil))
	if r.Code != http.StatusMethodNotAllowed {
		t.Fatal(r.Code)
	}
	// Request paths cannot touch even deliberately invalid collector paths.
	c.ProcRoot = "/no-such-proc"
	r = httptest.NewRecorder()
	handler(cache, c).ServeHTTP(r, httptest.NewRequest("GET", "/api/system", nil))
	if r.Code != 200 {
		t.Fatal(r.Code)
	}
}

func TestV3Config(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeTest(t, path, `{"training":[{"name":"jobs","type":"jsonl","root":"~/training"}],"tmux_panes_dir":"~/panes","logs":[{"name":"nohup","glob":"~/jobs/*/nohup.out","kind":"training"}]}`)
	c, err := loadConfig(path)
	if err != nil || len(c.Training) != 1 || len(c.Logs) != 1 || !filepath.IsAbs(c.TmuxPanesDir) || !filepath.IsAbs(c.Logs[0].Glob) || !filepath.IsAbs(c.Training[0].Root) {
		t.Fatal(c, err)
	}
	for _, body := range []string{
		`{"tail_lines":151}`, `{"logs":[{"name":"x","path":"a","glob":"b"}]}`,
		`{"logs":[{"name":"x","glob":"[broken"}]}`, `{"training":[{"name":"x","type":"bogus","root":"data"}]}`,
		`{"training":[{"name":"x","type":"jsonl","root":"a"},{"name":"x","type":"mlflow","root":"b"}]}`,
	} {
		writeTest(t, path, body)
		if _, err := loadConfig(path); err == nil {
			t.Fatalf("accepted config %s", body)
		}
	}
	writeTest(t, path, `{"training":[]}`)
	c, err = loadConfig(path)
	if err != nil || len(configuredTraining(c)) != 0 || len(configuredTraining(defaults())) != 1 {
		t.Fatal(c, err)
	}
}
func TestMetrics(t *testing.T) {
	g, e := parseGPULine(strings.TrimSpace(fixture(t, "nvidia-smi-query.csv")))
	if e != nil {
		t.Fatal(e)
	}
	g.Name = "name\"with\nline"
	cache := newCache()
	cache.metric("gpu", gpuMetrics(GPUSnapshot{Status: good(time.Now()), GPUs: []GPU{g}}))
	v := 25.0
	cache.metric("system", systemMetrics(SystemSnapshot{Status: good(time.Now()), CPU: CPU{Usage: &v, Cores: map[string]*float64{"cpu0": &v}}, Memory: Memory{Total: 100, Used: 50, Available: 50}, Disks: []Disk{{Path: "/", Status: good(time.Now()), Filesystem: "ext", Total: 100, Used: 10, AvailableBytes: 90}}}))
	r := httptest.NewRecorder()
	handler(cache, defaults()).ServeHTTP(r, httptest.NewRequest("GET", "/metrics", nil))
	text := r.Body.String()
	if r.Code != 200 || !strings.Contains(text, `glance_lab_cpu_usage_percent{cpu="total"} 25`) || !strings.Contains(text, "glance_lab_memory_used_bytes 50") || !strings.Contains(text, `name="name\"with\nline"`) || strings.Contains(text, "<nil>") {
		t.Fatal(text)
	}
	if strings.Contains(text, "glance_lab_gpu_fan_percent{") {
		t.Fatal("N/A must not become zero")
	}
	if strings.Count(text, "# TYPE glance_lab_cpu_usage_percent gauge") != 1 {
		t.Fatal("duplicate family metadata")
	}
}
func TestCacheConcurrentSnapshots(t *testing.T) {
	cache := newCache()
	h := handler(cache, defaults())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			cache.put("system", map[string]int{"counter": i})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			r := httptest.NewRecorder()
			h.ServeHTTP(r, httptest.NewRequest("GET", "/api/all", nil))
			if !json.Valid(r.Body.Bytes()) {
				t.Error("invalid aggregate")
			}
		}
	}()
	wg.Wait()
}
func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeTest(t, path, `{"listen":"127.0.0.1:8012","sample_seconds":3,"allowed_origins":["http://localhost:8000"],"tmux_snapshot":"~/snapshot.tsv"}`)
	c, e := loadConfig(path)
	if e != nil || c.Listen != "127.0.0.1:8012" || c.SampleSeconds != 3 || c.HistorySeconds != 3600 || !filepath.IsAbs(c.TmuxSnapshot) {
		t.Fatal(c, e)
	}
	for _, body := range []string{`{"unknown":1}`, `{"sample_seconds":0}`, `{"allowed_origins":["*"]}`, `{"session_limit":0}`, `{} {}`, `{"history_seconds":99999999}`} {
		if e := os.WriteFile(path, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := loadConfig(path); e == nil {
			t.Fatalf("accepted config %s", body)
		}
	}
}

type blockedWriter struct {
	header  http.Header
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockedWriter) Header() http.Header  { return w.header }
func (w *blockedWriter) WriteHeader(code int) {}
func (w *blockedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}
func TestSlowMetricsClientDoesNotBlockSampling(t *testing.T) {
	cache := newCache()
	cache.metric("gpu", "glance_lab_gpu_available 0\n")
	writer := &blockedWriter{header: make(http.Header), started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler(cache, defaults()).ServeHTTP(writer, httptest.NewRequest("GET", "/metrics", nil))
	}()
	defer func() { close(writer.release); <-done }()
	select {
	case <-writer.started:
	case <-time.After(time.Second):
		t.Fatal("handler never wrote")
	}
	published := make(chan struct{})
	go func() { cache.put("gpu", bad("test")); close(published) }()
	select {
	case <-published:
	case <-time.After(time.Second):
		t.Fatal("slow client holds sampling lock")
	}
}
