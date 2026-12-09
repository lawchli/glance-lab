package glance

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func buildDockerMuxFrame(stream byte, payload []byte) []byte {
	hdr := make([]byte, 8+len(payload))
	hdr[0] = stream
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(payload)))
	copy(hdr[8:], payload)
	return hdr
}

func TestLabDockerListingSortingLabelsAndStates(t *testing.T) {
	idUnhealthy := strings.Repeat("a", 64)
	idExitedErr := strings.Repeat("b", 64)
	idDead := strings.Repeat("c", 64)
	idRestart := strings.Repeat("d", 64)
	idStarting := strings.Repeat("e", 64)
	idHealthy := strings.Repeat("f", 64)
	idPaused := strings.Repeat("1", 64)
	idCreated := strings.Repeat("2", 64)
	idStopped := strings.Repeat("3", 64)
	idHidden := strings.Repeat("4", 64)

	var seenQueries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/containers/json" {
			seenQueries = append(seenQueries, r.URL.RawQuery)
			list := []labDockerContainerJSON{
				{
					ID:     idStopped,
					Names:  []string{"/zzz-stopped"},
					Image:  "alpine:3.20@sha256:deadbeef",
					State:  "exited",
					Status: "Exited (0) 2 hours ago",
					Labels: map[string]string{"glance.category": "ml"},
				},
				{
					ID:     idCreated,
					Names:  []string{"/init-job"},
					Image:  "busybox:latest",
					State:  "created",
					Status: "Created",
					Labels: map[string]string{"glance.category": "ml"},
				},
				{
					ID:     idPaused,
					Names:  []string{"/paused-worker"},
					Image:  "python:3.12",
					State:  "paused",
					Status: "Up 1 hour (Paused)",
					Labels: map[string]string{"glance.category": "ml"},
				},
				{
					ID:      idHealthy,
					Names:   []string{"/trainer-raw"},
					Image:   "pytorch/pytorch:2.4@sha256:123456",
					Created: time.Now().Add(-30 * time.Minute).Unix(),
					State:   "running",
					Status:  "Up 30 minutes (healthy)",
					Ports: []labDockerPortJSON{
						{IP: "0.0.0.0", PrivatePort: 6006, PublicPort: 16006, Type: "tcp"},
						{IP: "::", PrivatePort: 6006, PublicPort: 16006, Type: "tcp"},
						{IP: "0.0.0.0", PrivatePort: 8888, PublicPort: 8888, Type: "tcp"},
					},
					Labels: map[string]string{
						"glance.name":                "训练看板",
						"glance.description":         "TensorBoard 服务",
						"glance.url":                 "http://localhost:16006/",
						"glance.category":            "ml",
						"com.docker.compose.project": "lab-stack",
						"com.docker.compose.service": "tb",
					},
				},
				{
					ID:     idStarting,
					Names:  []string{"/starting-svc"},
					Image:  "redis:7",
					State:  "running",
					Status: "Up 3 seconds (health: starting)",
					Labels: map[string]string{
						"glance.category": "ml",
						"glance.url":      "https://grafana.example.com/d/lab",
					},
				},
				{
					ID:     idRestart,
					Names:  []string{"/restarting-svc"},
					Image:  "nginx:alpine",
					State:  "restarting",
					Status: "Restarting (1) 2 seconds ago",
					Labels: map[string]string{"glance.category": "ml"},
				},
				{
					ID:     idExitedErr,
					Names:  []string{"/oom-worker"},
					Image:  "worker:latest",
					State:  "exited",
					Status: "Exited (137) 5 minutes ago",
					Labels: map[string]string{"glance.category": "ml", "glance.url": "javascript:alert(1)"},
				},
				{
					ID:     idDead,
					Names:  []string{"/dead-svc"},
					Image:  "dead:latest",
					State:  "dead",
					Status: "Dead",
					Labels: map[string]string{"glance.category": "ml"},
				},
				{
					ID:     idUnhealthy,
					Names:  []string{"/api-unhealthy"},
					Image:  "api:latest",
					State:  "running",
					Status: "Up 4 hours (unhealthy)",
					Labels: map[string]string{"glance.category": "ml"},
				},
				{
					ID:     idHidden,
					Names:  []string{"/hidden-svc"},
					Image:  "secret:latest",
					State:  "running",
					Status: "Up 1 hour",
					Labels: map[string]string{"glance.hide": "true", "glance.category": "ml"},
				},
				{
					ID:     strings.Repeat("5", 64),
					Names:  []string{"/other-cat"},
					Image:  "other:latest",
					State:  "running",
					Status: "Up 1 hour",
					Labels: map[string]string{"glance.category": "web"},
				},
			}
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	showStats := false
	dw := &labDockerWidget{
		SockPath:  server.URL,
		Category:  "ml",
		ShowStats: &showStats,
	}
	dw.setID(101)
	if err := dw.initialize(); err != nil {
		t.Fatalf("initialize failed: %v", err)
	}
	dw.update(context.Background())

	if len(seenQueries) != 1 || seenQueries[0] != "all=true" {
		t.Fatalf("expected all=true query, got %v", seenQueries)
	}
	if !dw.available || len(dw.containers) != 9 {
		t.Fatalf("expected 9 visible containers, got avail=%v len=%d", dw.available, len(dw.containers))
	}

	// Verify priority ordering: alerts (unhealthy, dead, exited-137 sorted by name) -> restarting -> starting -> running -> paused -> created -> stopped
	gotOrder := make([]string, len(dw.containers))
	gotStates := make([]string, len(dw.containers))
	for i, c := range dw.containers {
		gotOrder[i] = c.Name
		gotStates[i] = c.StatusText
	}
	wantOrder := []string{
		"api-unhealthy",
		"dead-svc",
		"oom-worker",
		"restarting-svc",
		"starting-svc",
		"训练看板",
		"paused-worker",
		"init-job",
		"zzz-stopped",
	}
	wantStates := []string{
		"异常",
		"已故障",
		"异常退出",
		"重启中",
		"启动中",
		"运行中",
		"已暂停",
		"已创建",
		"已停止",
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] || gotStates[i] != wantStates[i] {
			t.Fatalf("index %d: got (%q, %q), want (%q, %q)\nfull=%v", i, gotOrder[i], gotStates[i], wantOrder[i], wantStates[i], gotOrder)
		}
	}

	// Verify metadata, port deduplication, image digest trimming, URL sanitization
	tb := dw.containers[5]
	if tb.ShortImage != "pytorch/pytorch:2.4" {
		t.Fatalf("unexpected ShortImage: %q", tb.ShortImage)
	}
	if tb.PortsText != ":16006→6006, :8888" {
		t.Fatalf("unexpected PortsText: %q", tb.PortsText)
	}
	if tb.URL != "http://localhost:16006/" || !tb.URLDynamicHost || tb.Stack != "lab-stack" {
		t.Fatalf("unexpected URL/Stack: %+v", tb)
	}
	extSvc := dw.containers[4]
	if extSvc.URL != "https://grafana.example.com/d/lab" || extSvc.URLDynamicHost {
		t.Fatalf("expected external URL without dynamic host rewrite, got %+v", extSvc)
	}
	if dw.containers[2].URL != "" {
		t.Fatalf("expected unsafe javascript: URL to be stripped, got %q", dw.containers[2].URL)
	}

	// Verify rendered output and summary
	html := string(dw.Render())
	for _, want := range []string{
		"运行 3/9", "3 异常", "只读", "训练看板", "lab-stack", ":16006→6006, :8888",
		`href="http://localhost:16006/" data-dynamic-host-url="http://localhost:16006/"`,
		`href="https://grafana.example.com/d/lab" target="_blank"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered HTML missing %q:\n%s", want, html)
		}
	}
	if strings.Contains(html, `data-dynamic-host-url="https://grafana.example.com/d/lab"`) {
		t.Fatalf("external glance.url must not attach data-dynamic-host-url:\n%s", html)
	}
	if strings.Contains(html, "hidden-svc") || strings.Contains(html, "other-cat") || strings.Contains(html, "javascript:") {
		t.Fatalf("rendered HTML leaked hidden/filtered/unsafe content:\n%s", html)
	}

	for rawURL, wantLocal := range map[string]bool{
		"http://localhost:6006/":            true,
		"http://127.0.0.1:8888/lab":         true,
		"http://0.0.0.0:7860/":              true,
		"http://[::1]:6006/":                true,
		"https://grafana.example.com/d/lab": false,
		"http://192.168.1.50:8080/":         false,
	} {
		if got := isDockerLocalHostURL(rawURL); got != wantLocal {
			t.Fatalf("isDockerLocalHostURL(%q) = %v, want %v", rawURL, got, wantLocal)
		}
	}

	// Verify running-only uses all=false
	dwRunning := &labDockerWidget{SockPath: server.URL, RunningOnly: true, ShowStats: &showStats}
	_ = dwRunning.initialize()
	dwRunning.update(context.Background())
	if seenQueries[len(seenQueries)-1] != "all=false" {
		t.Fatalf("expected all=false for running-only, got %q", seenQueries[len(seenQueries)-1])
	}
}

func TestLabDockerStatsCalculation(t *testing.T) {
	runID := strings.Repeat("a", 64)
	stopID := strings.Repeat("b", 64)

	var mu sync.Mutex
	statsCallCount := 0
	var statsIDs []string
	var statsQueries []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/containers/json":
			_ = json.NewEncoder(w).Encode([]labDockerContainerJSON{
				{ID: runID, Names: []string{"/runner"}, Image: "app:1", State: "running", Status: "Up 10m"},
				{ID: stopID, Names: []string{"/stopped"}, Image: "app:2", State: "exited", Status: "Exited (0) 1m ago"},
			})
		case "/containers/" + runID + "/stats":
			mu.Lock()
			statsCallCount++
			callNum := statsCallCount
			statsIDs = append(statsIDs, runID)
			statsQueries = append(statsQueries, r.URL.RawQuery)
			mu.Unlock()

			var payload labDockerStatsJSON
			payload.CPUStats.OnlineCPUs = 4
			if callNum == 1 {
				// Simulate Docker one-shot=true where precpu_stats is 0 on first read
				payload.CPUStats.CPUUsage.TotalUsage = 200_000_000
				payload.CPUStats.SystemCPUUsage = 10_000_000_000
			} else {
				payload.CPUStats.CPUUsage.TotalUsage = 300_000_000
				payload.CPUStats.SystemCPUUsage = 11_000_000_000
			}
			payload.MemoryStats.Usage = 300 * 1024 * 1024
			payload.MemoryStats.Limit = 2 * 1024 * 1024 * 1024
			payload.MemoryStats.Stats.InactiveFile = 100 * 1024 * 1024
			_ = json.NewEncoder(w).Encode(payload)
		default:
			mu.Lock()
			statsIDs = append(statsIDs, r.URL.Path)
			mu.Unlock()
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	dw := &labDockerWidget{
		SockPath:         server.URL,
		statsInitialWait: time.Second,
	}
	if err := dw.initialize(); err != nil {
		t.Fatal(err)
	}

	// Sample 1: memory available immediately; CPU waits for second sample
	dw.update(context.Background())

	mu.Lock()
	if statsCallCount != 1 || len(statsIDs) != 1 || statsIDs[0] != runID {
		mu.Unlock()
		t.Fatalf("expected stats only for running container, got count=%d ids=%v", statsCallCount, statsIDs)
	}
	if !strings.Contains(statsQueries[0], "stream=false") || !strings.Contains(statsQueries[0], "one-shot=true") {
		mu.Unlock()
		t.Fatalf("expected stream=false&one-shot=true, got %q", statsQueries[0])
	}
	mu.Unlock()

	dw.mu.Lock()
	st1 := dw.containers[0].Stats
	dw.mu.Unlock()
	if !st1.HasMem || st1.MemText != "200.0 MB" {
		t.Fatalf("expected 200.0 MB after subtracting inactive_file, got %+v", st1)
	}
	if st1.HasCPU {
		t.Fatalf("expected HasCPU=false when precpu_stats is 0 on first one-shot sample, got %+v", st1)
	}

	// Sample 2: reset statsLastAt to force synchronous refresh with preserved prevCPU
	dw.mu.Lock()
	dw.statsLastAt = time.Time{}
	dw.mu.Unlock()
	dw.update(context.Background())

	dw.mu.Lock()
	st2 := dw.containers[0].Stats
	dw.mu.Unlock()
	if !st2.HasCPU || st2.CPUText != "40.0%" {
		t.Fatalf("expected CPU 40.0%% on two-sample delta, got %+v", st2)
	}

	html := string(dw.Render())
	if !strings.Contains(html, "CPU 40.0%") || !strings.Contains(html, "200.0 MB") {
		t.Fatalf("rendered HTML missing CPU/Mem stats:\n%s", html)
	}

	// Unit test cgroup v1 cache subtraction & percpu fallback
	var v1 labDockerStatsJSON
	v1.CPUStats.CPUUsage.PercpuUsage = []uint64{10, 20}
	v1.CPUStats.CPUUsage.TotalUsage = 500
	v1.CPUStats.SystemCPUUsage = 2000
	v1.PreCPUStats.CPUUsage.TotalUsage = 400
	v1.PreCPUStats.SystemCPUUsage = 1000
	v1.MemoryStats.Usage = 150 * 1024 * 1024
	v1.MemoryStats.Stats.Cache = 50 * 1024 * 1024
	v1Stats, _ := computeLabDockerStats(&v1, labDockerCPUSample{}, false, labDockerContainerStats{})
	if !v1Stats.HasCPU || v1Stats.CPUText != "20.0%" || v1Stats.MemText != "100.0 MB" {
		t.Fatalf("unexpected cgroup v1 stats: %+v", v1Stats)
	}
}

func TestLabDockerStatsCPUWarmup(t *testing.T) {
	runID := strings.Repeat("a", 64)
	frozenID := strings.Repeat("c", 64)

	var mu sync.Mutex
	callsByID := map[string]int{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/containers/json":
			_ = json.NewEncoder(w).Encode([]labDockerContainerJSON{
				{ID: runID, Names: []string{"/active"}, Image: "app:1", State: "running", Status: "Up 1m"},
				{ID: frozenID, Names: []string{"/frozen"}, Image: "app:2", State: "running", Status: "Up 1m"},
			})
		case "/containers/" + runID + "/stats":
			mu.Lock()
			callsByID[runID]++
			n := callsByID[runID]
			mu.Unlock()
			var payload labDockerStatsJSON
			payload.CPUStats.OnlineCPUs = 2
			payload.CPUStats.CPUUsage.TotalUsage = uint64(n) * 100_000_000
			payload.CPUStats.SystemCPUUsage = uint64(n) * 1_000_000_000
			payload.MemoryStats.Usage = 128 * 1024 * 1024
			_ = json.NewEncoder(w).Encode(payload)
		case "/containers/" + frozenID + "/stats":
			mu.Lock()
			callsByID[frozenID]++
			mu.Unlock()
			// Constant SystemCPUUsage so HasCPU remains false even after sample 2
			var payload labDockerStatsJSON
			payload.CPUStats.OnlineCPUs = 2
			payload.CPUStats.CPUUsage.TotalUsage = 100_000_000
			payload.CPUStats.SystemCPUUsage = 1_000_000_000
			payload.MemoryStats.Usage = 64 * 1024 * 1024
			_ = json.NewEncoder(w).Encode(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	dw := &labDockerWidget{
		SockPath:            server.URL,
		StatsInterval:       durationField(10 * time.Second),
		statsInitialWait:    time.Second,
		statsWarmupInterval: 25 * time.Millisecond,
	}
	if err := dw.initialize(); err != nil {
		t.Fatal(err)
	}

	// Update 1: initial baseline sample (mem available, CPU pending)
	dw.update(context.Background())
	dw.mu.Lock()
	activeStats := dw.statsCache[runID]
	dw.mu.Unlock()
	if !activeStats.HasMem || activeStats.HasCPU {
		t.Fatalf("after sample 1 expected HasMem=true HasCPU=false, got %+v", activeStats)
	}

	// Wait past warmup interval (still far below 10s StatsInterval)
	time.Sleep(35 * time.Millisecond)

	// Update 2: warmup fetches sample 2 synchronously within waitDur and populates CPU immediately
	dw.update(context.Background())
	dw.mu.Lock()
	activeStats = dw.statsCache[runID]
	frozenStats := dw.statsCache[frozenID]
	dw.mu.Unlock()
	if !activeStats.HasCPU || activeStats.CPUText != "20.0%" {
		t.Fatalf("expected immediate CPU 20.0%% after warmup update, got %+v", activeStats)
	}
	if frozenStats.HasCPU {
		t.Fatalf("expected frozen container HasCPU=false, got %+v", frozenStats)
	}

	// Wait past warmup interval again: warmup must NOT tight-loop even though frozenID has HasCPU=false
	time.Sleep(35 * time.Millisecond)
	dw.update(context.Background())

	mu.Lock()
	gotRun, gotFrozen := callsByID[runID], callsByID[frozenID]
	mu.Unlock()
	if gotRun != 2 || gotFrozen != 2 {
		t.Fatalf("expected warmup to run once per container (2 calls total), got active=%d frozen=%d", gotRun, gotFrozen)
	}
}

func TestLabDockerLogsDecodingAndEndpoint(t *testing.T) {
	// 1. Direct decoder tests: multiplexed stdout+stderr, ANSI, CR overwrite, truncated trailing frame
	var muxBuf bytes.Buffer
	muxBuf.Write(buildDockerMuxFrame(1, []byte("\x1b[32mINFO\x1b[0m boot\r\n")))
	muxBuf.Write(buildDockerMuxFrame(2, []byte("step 1\rstep 2\n")))
	// Truncated trailing frame claiming 100 bytes but only 7 bytes present
	trunc := make([]byte, 8+7)
	trunc[0] = 1
	binary.BigEndian.PutUint32(trunc[4:8], 100)
	copy(trunc[8:], "partial")
	muxBuf.Write(trunc)

	lines := decodeDockerLogStream("application/vnd.docker.multiplexed-stream", muxBuf.Bytes(), 10)
	wantLines := []string{"INFO boot", "step 2", "partial"}
	if len(lines) != len(wantLines) {
		t.Fatalf("got %d lines %v, want %v", len(lines), lines, wantLines)
	}
	for i := range wantLines {
		if lines[i] != wantLines[i] {
			t.Fatalf("line %d = %q, want %q", i, lines[i], wantLines[i])
		}
	}

	// TTY raw stream test + tail limit
	ttyLines := decodeDockerLogStream("application/vnd.docker.raw-stream", []byte("a\r\nb\r\n\x1b[31mc\x1b[0m\r\n\n"), 2)
	if len(ttyLines) != 2 || ttyLines[0] != "b" || ttyLines[1] != "c" {
		t.Fatalf("unexpected TTY decoded lines: %v", ttyLines)
	}

	// 2. Endpoint tests
	cid := strings.Repeat("a", 64)
	hiddenID := strings.Repeat("b", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/containers/json":
			_ = json.NewEncoder(w).Encode([]labDockerContainerJSON{
				{ID: cid, Names: []string{"/web"}, Image: "nginx", State: "running", Status: "Up 1m"},
				{ID: hiddenID, Names: []string{"/secret"}, Image: "sec", State: "running", Status: "Up 1m", Labels: map[string]string{"glance.hide": "true"}},
			})
		case "/containers/" + cid + "/logs":
			if got := r.URL.Query().Get("tail"); got != "25" {
				t.Errorf("expected tail=25, got %q", got)
			}
			w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
			_, _ = w.Write(buildDockerMuxFrame(1, []byte("hello docker\n")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	showStats := false
	dw := &labDockerWidget{SockPath: server.URL, ShowStats: &showStats}
	dw.setID(7)
	_ = dw.initialize()
	dw.update(context.Background())

	app := &application{widgetByID: map[uint64]widget{7: dw}}

	// Valid request
	req := httptest.NewRequest(http.MethodGet, "/api/lab/docker/logs?widget=7&id="+cid+"&lines=25", nil)
	rec := httptest.NewRecorder()
	app.handleLabDockerLogsRequest(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hello docker"`) {
		t.Fatalf("expected 200 with logs, got %d: %s", rec.Code, rec.Body.String())
	}

	// Invalid ID -> 400
	badReq := httptest.NewRequest(http.MethodGet, "/api/lab/docker/logs?id=not-hex!", nil)
	badRec := httptest.NewRecorder()
	app.handleLabDockerLogsRequest(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid ID, got %d", badRec.Code)
	}

	// Hidden container -> 404
	hidReq := httptest.NewRequest(http.MethodGet, "/api/lab/docker/logs?widget=7&id="+hiddenID, nil)
	hidRec := httptest.NewRecorder()
	app.handleLabDockerLogsRequest(hidRec, hidReq)
	if hidRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for hidden container, got %d: %s", hidRec.Code, hidRec.Body.String())
	}

	// Auth required -> 401
	app.RequiresAuth = true
	authReq := httptest.NewRequest(http.MethodGet, "/api/lab/docker/logs?widget=7&id="+cid, nil)
	authRec := httptest.NewRecorder()
	app.handleLabDockerLogsRequest(authRec, authReq)
	if authRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when unauthenticated, got %d", authRec.Code)
	}
}

func TestLabDockerActionsAndGuardrails(t *testing.T) {
	idApp := strings.Repeat("a", 64)
	idGlance := strings.Repeat("b", 64)
	idWorker := strings.Repeat("c", 64)
	idLabelProt := strings.Repeat("d", 64)
	idComposeProt := strings.Repeat("e", 64)

	var mu sync.Mutex
	var actionCalls []string
	appState := "running"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/containers/json" && r.Method == http.MethodGet {
			mu.Lock()
			st := appState
			mu.Unlock()
			_ = json.NewEncoder(w).Encode([]labDockerContainerJSON{
				{ID: idApp, Names: []string{"/demo-app"}, Image: "demo:1", State: st, Status: "Up 1m"},
				{ID: idGlance, Names: []string{"/glance-lab"}, Image: "glance:local", State: "exited", Status: "Exited (0) 1m ago"},
				{ID: idWorker, Names: []string{"/worker-01"}, Image: "worker:1", State: "running", Status: "Up 1m"},
				{ID: idLabelProt, Names: []string{"/labeled-svc"}, Image: "svc:1", State: "paused", Status: "Up 1m (Paused)", Labels: map[string]string{"glance.protected": "true"}},
				{ID: idComposeProt, Names: []string{"/proj-db-1"}, Image: "postgres:16", State: "running", Status: "Up 1m", Labels: map[string]string{"com.docker.compose.service": "db"}},
			})
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/containers/") {
			mu.Lock()
			call := r.URL.Path
			if r.URL.RawQuery != "" {
				call += "?" + r.URL.RawQuery
			}
			actionCalls = append(actionCalls, call)
			switch {
			case strings.HasSuffix(r.URL.Path, "/stop"):
				appState = "exited"
			case strings.HasSuffix(r.URL.Path, "/start"):
				appState = "running"
			case strings.HasSuffix(r.URL.Path, "/pause"):
				appState = "paused"
			case strings.HasSuffix(r.URL.Path, "/unpause"):
				appState = "running"
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	// 1. Default allow-actions: false -> no action buttons and 403 on POST with 0 Docker calls
	showStats := false
	dwReadOnly := &labDockerWidget{
		SockPath:  server.URL,
		ShowStats: &showStats,
	}
	dwReadOnly.setID(1)
	_ = dwReadOnly.initialize()
	dwReadOnly.update(context.Background())

	roHTML := string(dwReadOnly.Render())
	if strings.Contains(roHTML, "data-lab-docker-action") || !strings.Contains(roHTML, "只读") {
		t.Fatalf("read-only widget rendered action buttons or missed read-only badge:\n%s", roHTML)
	}

	roApp := &application{widgetByID: map[uint64]widget{1: dwReadOnly}}
	roReq := httptest.NewRequest(http.MethodPost, "/api/lab/docker/action", strings.NewReader(fmt.Sprintf(`{"widget_id":1,"id":%q,"action":"stop"}`, idApp)))
	roReq.Header.Set("Content-Type", "application/json")
	roRec := httptest.NewRecorder()
	roApp.handleLabDockerActionRequest(roRec, roReq)
	if roRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when allow-actions=false, got %d: %s", roRec.Code, roRec.Body.String())
	}
	if len(actionCalls) != 0 {
		t.Fatalf("expected 0 Docker POST calls when read-only, got %v", actionCalls)
	}

	// 2. allow-actions: true with protected list
	dw := &labDockerWidget{
		SockPath:     server.URL,
		AllowActions: true,
		Protected:    []string{"glance-lab", "worker-*", "db"},
		ShowStats:    &showStats,
	}
	dw.setID(2)
	_ = dw.initialize()
	dw.update(context.Background())

	rwHTML := string(dw.Render())
	if !strings.Contains(rwHTML, `data-lab-docker-action="stop"`) || !strings.Contains(rwHTML, "受保护") {
		t.Fatalf("expected action buttons and protected badge in writable mode:\n%s", rwHTML)
	}

	pg := &page{Slug: "lab"}
	app := &application{
		widgetByID:     map[uint64]widget{2: dw},
		widgetPageByID: map[uint64]*page{2: pg},
	}

	postAction := func(body string, headers ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/lab/docker/action", strings.NewReader(body))
		hasCT := false
		for i := 0; i+1 < len(headers); i += 2 {
			if strings.EqualFold(headers[i], "Content-Type") {
				hasCT = true
				if headers[i+1] == "" {
					continue
				}
			}
			req.Header.Set(headers[i], headers[i+1])
		}
		if !hasCT {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		app.handleLabDockerActionRequest(rec, req)
		return rec
	}

	// Protected checks: stop/restart/pause blocked on exact name, glob, label, compose service
	for _, tc := range []struct {
		id     string
		action string
	}{
		{idGlance, "restart"},
		{idWorker, "stop"},
		{idLabelProt, "pause"},
		{idComposeProt, "stop"},
	} {
		rec := postAction(fmt.Sprintf(`{"widget_id":2,"id":%q,"action":%q}`, tc.id, tc.action))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for protected (%s, %s), got %d: %s", tc.id[:12], tc.action, rec.Code, rec.Body.String())
		}
	}
	if len(actionCalls) != 0 {
		t.Fatalf("expected 0 Docker POST calls for blocked protected actions, got %v", actionCalls)
	}

	// Protected containers CAN be started or unpaused
	if rec := postAction(fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idGlance)); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 starting protected stopped container, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := postAction(fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"unpause"}`, idLabelProt)); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 unpausing protected paused container, got %d: %s", rec.Code, rec.Body.String())
	}

	// Unprotected container full lifecycle: stop -> start -> pause -> unpause -> restart
	for _, act := range []string{"stop", "start", "pause", "unpause", "restart"} {
		rec := postAction(fmt.Sprintf(`{"widget_id":2,"id":%q,"action":%q}`, idApp, act))
		if rec.Code != http.StatusOK {
			t.Fatalf("action %s failed: %d: %s", act, rec.Code, rec.Body.String())
		}
	}

	wantCalls := []string{
		"/containers/" + idGlance + "/start",
		"/containers/" + idLabelProt + "/unpause",
		"/containers/" + idApp + "/stop?t=10",
		"/containers/" + idApp + "/start",
		"/containers/" + idApp + "/pause",
		"/containers/" + idApp + "/unpause",
		"/containers/" + idApp + "/restart?t=10",
	}
	if len(actionCalls) != len(wantCalls) {
		t.Fatalf("got calls %v, want %v", actionCalls, wantCalls)
	}
	for i := range wantCalls {
		if actionCalls[i] != wantCalls[i] {
			t.Fatalf("call %d = %q, want %q", i, actionCalls[i], wantCalls[i])
		}
	}

	// Disallowed action, invalid ID, cross-origin/same-site Sec-Fetch-Site, non-JSON Content-Type, and unauthenticated
	for _, bad := range []struct {
		name    string
		body    string
		hdrs    []string
		wantErr int
	}{
		{"disallowed remove", fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"remove"}`, idApp), nil, http.StatusBadRequest},
		{"disallowed exec", fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"exec"}`, idApp), nil, http.StatusBadRequest},
		{"invalid id", `{"widget_id":2,"id":"bad-id","action":"start"}`, nil, http.StatusBadRequest},
		{"cross-site sec-fetch-site", fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idApp), []string{"Sec-Fetch-Site", "cross-site"}, http.StatusForbidden},
		{"same-site sec-fetch-site", fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idApp), []string{"Sec-Fetch-Site", "same-site"}, http.StatusForbidden},
		{"same-site text/plain", fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idApp), []string{"Sec-Fetch-Site", "same-site", "Content-Type", "text/plain"}, http.StatusForbidden},
		{"text/plain content-type", fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idApp), []string{"Content-Type", "text/plain"}, http.StatusUnsupportedMediaType},
		{"form content-type", fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idApp), []string{"Content-Type", "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
		{"missing content-type", fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idApp), []string{"Content-Type", ""}, http.StatusUnsupportedMediaType},
	} {
		rec := postAction(bad.body, bad.hdrs...)
		if rec.Code != bad.wantErr {
			t.Fatalf("%s: got %d, want %d (%s)", bad.name, rec.Code, bad.wantErr, rec.Body.String())
		}
	}

	// Allowed Sec-Fetch-Site values (same-origin, none) and JSON with charset parameter
	for _, good := range [][]string{
		{"Sec-Fetch-Site", "same-origin", "Content-Type", "application/json; charset=utf-8"},
		{"Sec-Fetch-Site", "none", "Content-Type", "application/json"},
	} {
		rec := postAction(fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idApp), good...)
		if rec.Code != http.StatusOK {
			t.Fatalf("headers=%v: expected 200, got %d (%s)", good, rec.Code, rec.Body.String())
		}
	}

	app.RequiresAuth = true
	unauthRec := postAction(fmt.Sprintf(`{"widget_id":2,"id":%q,"action":"start"}`, idApp))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when unauthenticated, got %d", unauthRec.Code)
	}
}

func TestLabDockerYAMLConfigAndExample(t *testing.T) {
	var ws widgets
	if err := yaml.Unmarshal([]byte("- type: lab-docker\n"), &ws); err != nil {
		t.Fatalf("yaml unmarshal failed: %v", err)
	}
	dw, ok := ws[0].(*labDockerWidget)
	if !ok {
		t.Fatalf("expected *labDockerWidget, got %T", ws[0])
	}
	if err := dw.initialize(); err != nil {
		t.Fatalf("initialize failed: %v", err)
	}
	if dw.AllowActions {
		t.Fatal("expected allow-actions to default to false")
	}
	if !dw.showStatsEnabled() || dw.effectiveLogLines() != 50 || dw.effectiveMaxContainers() != 8 {
		t.Fatalf("unexpected defaults: showStats=%v logLines=%d max=%d", dw.showStatsEnabled(), dw.effectiveLogLines(), dw.effectiveMaxContainers())
	}
	if dw.LabSection() != "portal" || dw.defaultLabKey() != "docker" {
		t.Fatalf("unexpected section/key: %q / %q", dw.LabSection(), dw.defaultLabKey())
	}

	// Verify config/glance.example.yml parses cleanly and includes lab-docker safely
	examplePath := filepath.Join("..", "..", "config", "glance.example.yml")
	rawYAML, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatalf("reading example config: %v", err)
	}
	t.Setenv("GLANCE_LAB_HOST", "127.0.0.1")
	t.Setenv("GLANCE_LAB_PORT", "8000")

	// Resolve assets-path from repo root during test
	origWD, _ := os.Getwd()
	repoRoot := filepath.Clean(filepath.Join(origWD, "..", ".."))
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	cfg, err := newConfigFromYAMLWithPath(rawYAML, filepath.Join(repoRoot, "config", "glance.example.yml"))
	if err != nil {
		t.Fatalf("parsing glance.example.yml failed: %v", err)
	}

	var found *labDockerWidget
	for _, col := range cfg.Pages[0].Columns {
		for _, w := range col.Widgets {
			if d, ok := w.(*labDockerWidget); ok {
				found = d
			}
		}
	}
	if found == nil {
		t.Fatal("glance.example.yml does not contain a lab-docker widget")
	}
	if found.AllowActions {
		t.Fatal("expected lab-docker in glance.example.yml to keep allow-actions: false")
	}

	// Verify example protected list covers both Compose-generated container names and service names
	for _, tc := range []struct {
		name          string
		c             labDockerContainerJSON
		wantProtected bool
	}{
		{
			name:          "compose glance-lab container",
			c:             labDockerContainerJSON{ID: strings.Repeat("a", 64), Names: []string{"/glance-lab-glance-lab-1"}, Labels: map[string]string{"com.docker.compose.service": "glance-lab"}},
			wantProtected: true,
		},
		{
			name:          "compose collector container",
			c:             labDockerContainerJSON{ID: strings.Repeat("b", 64), Names: []string{"/glance-lab-collector-1"}, Labels: map[string]string{"com.docker.compose.service": "collector"}},
			wantProtected: true,
		},
		{
			name:          "standalone collector container",
			c:             labDockerContainerJSON{ID: strings.Repeat("c", 64), Names: []string{"/glance-lab-collector"}},
			wantProtected: true,
		},
		{
			name:          "unrelated container",
			c:             labDockerContainerJSON{ID: strings.Repeat("d", 64), Names: []string{"/trainer-1"}, Labels: map[string]string{"com.docker.compose.service": "trainer"}},
			wantProtected: false,
		},
	} {
		if got := found.isProtectedContainer(&tc.c); got != tc.wantProtected {
			t.Fatalf("%s: isProtectedContainer = %v, want %v (protected=%v)", tc.name, got, tc.wantProtected, found.Protected)
		}
	}

	// Verify docker-compose.yml labels both glance-lab and collector with glance.protected=true
	composeBytes, err := os.ReadFile(filepath.Join(repoRoot, "docker-compose.yml"))
	if err != nil {
		t.Fatalf("reading docker-compose.yml: %v", err)
	}
	var composeDoc struct {
		Services map[string]struct {
			Labels []string `yaml:"labels"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(composeBytes, &composeDoc); err != nil {
		t.Fatalf("parsing docker-compose.yml: %v", err)
	}
	for _, svc := range []string{"glance-lab", "collector"} {
		s, ok := composeDoc.Services[svc]
		if !ok {
			t.Fatalf("docker-compose.yml missing service %q", svc)
		}
		hasLabel := false
		for _, lbl := range s.Labels {
			if strings.TrimSpace(lbl) == "glance.protected=true" {
				hasLabel = true
				break
			}
		}
		if !hasLabel {
			t.Fatalf("docker-compose.yml service %q missing glance.protected=true label: %v", svc, s.Labels)
		}
	}
}
