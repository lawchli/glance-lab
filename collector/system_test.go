package main

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProcParsers(t *testing.T) {
	ticks, boot, e := parseStat(fixture(t, "proc-stat.txt"))
	if e != nil || len(ticks) != 21 || boot != 1794921873 {
		t.Fatalf("%d %d %v", len(ticks), boot, e)
	}
	cpu := ticks["cpu"]
	if cpu.Idle != 178905072+58971 {
		t.Fatal(cpu)
	}
	next := CPUTicks{cpu.Total + 200, cpu.Idle + 150}
	if got := cpuUsage(cpu, next); got == nil || *got != 25 {
		t.Fatalf("usage %v", got)
	}
	if cpuUsage(cpu, cpu) != nil || cpuUsage(next, cpu) != nil {
		t.Fatal("bad deltas should be unknown")
	}
	guest, _, e := parseStat("cpu 10 0 0 10 0 0 0 0 10 0\n")
	if e != nil || guest["cpu"].Total != 20 {
		t.Fatal("guest double counted")
	}
	mem, e := parseMeminfo(fixture(t, "proc-meminfo.txt"))
	if e != nil || mem.Total != 12246884*1024 || mem.Available != 10657680*1024 || mem.Used != 1589204*1024 || mem.SwapUsed != 0 {
		t.Fatalf("%+v %v", mem, e)
	}
	mem, e = parseMeminfo("MemTotal: 100 kB\nMemFree: 10 kB\nCached: 20 kB\nShmem: 5 kB\n")
	if e != nil || mem.Available != 25*1024 {
		t.Fatalf("fallback %+v %v", mem, e)
	}
	for _, s := range []string{"", "cpu 1 nope 0 0", "cpu 1 2"} {
		if _, _, e := parseStat(s); e == nil {
			t.Fatal("invalid CPU accepted")
		}
	}
	if _, e := parseMeminfo("MemTotal: bad kB"); e == nil {
		t.Fatal("invalid memory accepted")
	}
}
func TestSystemFixtureSampling(t *testing.T) {
	root := t.TempDir()
	for name, fixtureName := range map[string]string{"stat": "proc-stat.txt", "meminfo": "proc-meminfo.txt", "loadavg": "proc-loadavg.txt", "uptime": "proc-uptime.txt"} {
		writeTest(t, filepath.Join(root, name), fixture(t, fixtureName))
	}
	c := defaults()
	c.ProcRoot = root
	c.HwmonRoot = filepath.Join(root, "no-hwmon")
	c.DiskPaths = []string{root, filepath.Join(root, "missing")}
	cache := newCache()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); systemLoop(ctx, c, cache) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool { return strings.Contains(string(cache.get("system")), `"uptime":94529.93`) })
	var s SystemSnapshot
	if e := json.Unmarshal(cache.get("system"), &s); e != nil {
		t.Fatal(e)
	}
	if !s.Available || s.CPU.Usage != nil || len(s.CPU.Cores) != 20 || len(s.Load) != 3 || s.Load[0] != 0.21 || s.Temperatures.Available || len(s.Disks) != 2 || !s.Disks[0].Available || s.Disks[1].Available || len(s.History) != 1 {
		t.Fatalf("unexpected system sample %+v", s)
	}
}
func TestTemperatures(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "hwmon0")
	writeTest(t, filepath.Join(dir, "name"), "coretemp\n")
	writeTest(t, filepath.Join(dir, "temp1_input"), "43500\n")
	writeTest(t, filepath.Join(dir, "temp1_label"), "Package id 0\n")
	writeTest(t, filepath.Join(dir, "temp2_input"), "unavailable\n")
	s := readTemps(root, time.Now())
	if !s.Available || len(s.Sensors) != 1 || math.Abs(s.Sensors[0].Celsius-43.5) > 0.001 {
		t.Fatalf("%+v", s)
	}
}
func TestRingWrap(t *testing.T) {
	r := newRing[int](3)
	if len(r.list()) != 0 {
		t.Fatal("initial history not empty")
	}
	for i := 0; i < 5; i++ {
		r.add(i)
	}
	v := r.list()
	if len(v) != 3 || v[0] != 2 || v[2] != 4 {
		t.Fatal(v)
	}
	v[0] = 99
	if r.list()[0] != 2 {
		t.Fatal("history alias")
	}
}
func writeTest(t *testing.T, path, text string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte(text), 0600); e != nil {
		t.Fatal(e)
	}
}
func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("background sample timeout")
}

func TestTemperatureNotFinite(t *testing.T) {
	root := t.TempDir()
	writeTest(t, filepath.Join(root, "hwmon0", "temp1_input"), "NaN")
	s := readTemps(root, time.Now())
	if s.Available || len(s.Sensors) != 0 {
		t.Fatal("invalid temperature accepted")
	}
}
