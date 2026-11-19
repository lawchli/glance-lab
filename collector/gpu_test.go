package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, e := os.ReadFile(filepath.Join("samples", name))
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
func TestGPUCSV(t *testing.T) {
	for _, file := range []string{"nvidia-smi-query.csv", "nvidia-smi-query-with-header.csv"} {
		lines := strings.Split(strings.TrimSpace(fixture(t, file)), "\n")
		g, e := parseGPULine(lines[len(lines)-1])
		if e != nil {
			t.Fatal(e)
		}
		if g.Index != 0 || g.UUID == "" || g.Fan != nil || g.Power.Limit != nil || *g.Memory.Used != 906*1024*1024 || *g.Utilization.GPU != 1 || *g.Temperature != 44 || *g.Pstate != "P8" {
			t.Fatalf("unexpected GPU: %+v", g)
		}
	}
	for _, line := range []string{"", "0,broken", strings.Replace(strings.TrimSpace(fixture(t, "nvidia-smi-query.csv")), "4.56", "NaN", 1)} {
		if _, e := parseGPULine(line); e == nil {
			t.Fatalf("accepted malformed GPU CSV %q", line)
		}
	}
}
func TestComputeCSV(t *testing.T) {
	apps, e := parseComputeApps(strings.NewReader(fixture(t, "nvidia-smi-compute-apps.csv")))
	if e != nil || len(apps) != 0 {
		t.Fatalf("%v %v", apps, e)
	}
	apps, e = parseComputeApps(strings.NewReader("GPU-first, 12, python, 123\nGPU-second, 13, app, [N/A]\n"))
	if e != nil || len(apps) != 2 || apps[0].PID != 12 || *apps[0].UsedMemory != 123*1024*1024 || apps[1].UsedMemory != nil {
		t.Fatalf("%v %v", apps, e)
	}
	if _, e = parseComputeApps(strings.NewReader("GPU-x, bad, app, 10")); e == nil {
		t.Fatal("accepted bad PID")
	}
}
func TestGPUServiceMultipleDevices(t *testing.T) {
	c := defaults()
	s := &gpuService{config: c, cache: newCache(), histories: map[string]*Ring[GPUPoint]{}, snap: GPUSnapshot{GPUs: []GPU{}}}
	g, e := parseGPULine(strings.TrimSpace(fixture(t, "nvidia-smi-query.csv")))
	if e != nil {
		t.Fatal(e)
	}
	s.update(g)
	other := g
	other.Index = 1
	other.UUID = "GPU-second"
	s.update(other)
	s.update(g)
	if len(s.snap.GPUs) != 2 || len(s.snap.GPUs[0].History) != 2 || len(s.snap.GPUs[1].History) != 1 {
		t.Fatal("multi GPU history mixed")
	}
	s.failure()
	if s.snap.Available || !s.snap.Stale || !strings.Contains(s.cache.metrics["gpu"], "glance_lab_gpu_available 0") {
		t.Fatal("missing failure state")
	}
}
func TestGPUStreamCancellation(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess test")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "nvidia-smi")
	line := strings.TrimSpace(fixture(t, "nvidia-smi-query.csv"))
	script := "#!/bin/sh\nprintf '%s\\n' '" + line + "'\nexec sleep 30\n"
	if e := os.WriteFile(path, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	count := 0
	start := time.Now()
	streamGPU(ctx, path, 2, func(g GPU) { count++ })
	if count != 1 || time.Since(start) > 3*time.Second {
		t.Fatalf("stream cleanup count=%d duration=%s", count, time.Since(start))
	}
}
func TestGPUStreamRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess test")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "nvidia-smi")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\ncase \"$1\" in --query-gpu=*) printf x >> '" + calls + "'; printf '%s\\n' '" + strings.TrimSpace(fixture(t, "nvidia-smi-query.csv")) + "';; esac\n"
	if e := os.WriteFile(path, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	c := defaults()
	c.NvidiaSMI = path
	ctx, cancel := context.WithTimeout(context.Background(), 1300*time.Millisecond)
	defer cancel()
	gpuLoop(ctx, c, newCache())
	b, e := os.ReadFile(calls)
	if e != nil || len(b) < 2 {
		t.Fatalf("stream not restarted: %q %v", b, e)
	}
}

func TestHistoryExpiryDuringGPUOutage(t *testing.T) {
	c := defaults()
	g, e := parseGPULine(strings.TrimSpace(fixture(t, "nvidia-smi-query.csv")))
	if e != nil {
		t.Fatal(e)
	}
	g.History = []GPUPoint{{Time: time.Now().Unix() - 3601}, {Time: time.Now().Unix()}}
	s := &gpuService{config: c, cache: newCache(), snap: GPUSnapshot{GPUs: []GPU{g}}}
	s.failure()
	if len(s.snap.GPUs[0].History) != 1 {
		t.Fatal("expired samples survived outage")
	}
}
func TestGPUUnavailable(t *testing.T) {
	c := defaults()
	c.NvidiaSMI = filepath.Join(t.TempDir(), "no-nvidia-smi")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	cache := newCache()
	gpuLoop(ctx, c, cache)
	if !strings.Contains(string(cache.get("gpu")), `"available":false`) || !strings.Contains(string(cache.get("gpu")), `"gpus":[]`) {
		t.Fatal(string(cache.get("gpu")))
	}
}
