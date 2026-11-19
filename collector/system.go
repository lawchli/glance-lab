package main

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type CPUTicks struct{ Total, Idle uint64 }

func parseStat(text string) (map[string]CPUTicks, int64, error) {
	out := map[string]CPUTicks{}
	var boot int64
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if f[0] == "btime" && len(f) == 2 {
			boot, _ = strconv.ParseInt(f[1], 10, 64)
		}
		if f[0] != "cpu" && !(strings.HasPrefix(f[0], "cpu") && len(f[0]) > 3 && f[0][3] >= '0' && f[0][3] <= '9') {
			continue
		}
		if len(f) < 5 {
			return nil, 0, fmt.Errorf("invalid CPU counters")
		}
		var t CPUTicks
		for i := 1; i < len(f) && i <= 8; i++ {
			n, e := strconv.ParseUint(f[i], 10, 64)
			if e != nil {
				return nil, 0, fmt.Errorf("invalid CPU counter")
			}
			t.Total += n
			if i == 4 || i == 5 {
				t.Idle += n
			}
		}
		out[f[0]] = t
	}
	if _, ok := out["cpu"]; !ok {
		return nil, 0, fmt.Errorf("missing CPU counters")
	}
	return out, boot, nil
}
func cpuUsage(a, b CPUTicks) *float64 {
	if b.Total <= a.Total || b.Idle < a.Idle {
		return nil
	}
	dt := b.Total - a.Total
	idle := b.Idle - a.Idle
	if idle > dt {
		return nil
	}
	v := 100 * float64(dt-idle) / float64(dt)
	return &v
}

type Memory struct {
	Total       uint64  `json:"total"`
	Available   uint64  `json:"available"`
	Used        uint64  `json:"used"`
	UsedPercent float64 `json:"used_percent"`
	SwapTotal   uint64  `json:"swap_total"`
	SwapUsed    uint64  `json:"swap_used"`
}

func parseMeminfo(s string) (Memory, error) {
	vals := map[string]uint64{}
	scan := bufio.NewScanner(strings.NewReader(s))
	for scan.Scan() {
		f := strings.Fields(scan.Text())
		if len(f) < 2 {
			continue
		}
		v, e := strconv.ParseUint(f[1], 10, 64)
		if e != nil {
			return Memory{}, fmt.Errorf("invalid memory counter")
		}
		if len(f) > 2 && f[2] == "kB" {
			v *= 1024
		}
		vals[strings.TrimSuffix(f[0], ":")] = v
	}
	total := vals["MemTotal"]
	if total == 0 {
		return Memory{}, fmt.Errorf("missing MemTotal")
	}
	avail, ok := vals["MemAvailable"]
	if !ok {
		avail = vals["MemFree"] + vals["Buffers"] + vals["Cached"] + vals["SReclaimable"]
		if avail >= vals["Shmem"] {
			avail -= vals["Shmem"]
		}
	}
	avail = min(avail, total)
	swap := vals["SwapTotal"]
	return Memory{total, avail, total - avail, 100 * float64(total-avail) / float64(total), swap, swap - min(swap, vals["SwapFree"])}, scan.Err()
}

type CPU struct {
	Usage *float64            `json:"usage_percent"`
	Cores map[string]*float64 `json:"cores"`
}
type Temperature struct {
	Sensor  string  `json:"sensor"`
	Label   string  `json:"label"`
	Celsius float64 `json:"celsius"`
}
type Temperatures struct {
	Status
	Sensors []Temperature `json:"sensors"`
}
type Disk struct {
	Path string `json:"path"`
	Status
	Filesystem     string `json:"filesystem"`
	Total          uint64 `json:"total"`
	Used           uint64 `json:"used"`
	AvailableBytes uint64 `json:"available_bytes"`
}
type SystemPoint struct {
	Time       int64    `json:"time"`
	CPU        *float64 `json:"cpu"`
	MemUsed    uint64   `json:"mem_used"`
	MemPercent float64  `json:"mem_percent"`
}
type SystemSnapshot struct {
	Status
	CPU          CPU           `json:"cpu"`
	Load         []float64     `json:"load"`
	Memory       Memory        `json:"memory"`
	Uptime       float64       `json:"uptime"`
	Temperatures Temperatures  `json:"temperatures"`
	Disks        []Disk        `json:"disks"`
	History      []SystemPoint `json:"history"`
}

func readText(path string) (string, error) { b, e := os.ReadFile(path); return string(b), e }
func readTemps(root string, now time.Time) Temperatures {
	t := Temperatures{Status: bad("no readable temperature sensors"), Sensors: []Temperature{}}
	paths, _ := filepath.Glob(filepath.Join(root, "hwmon*", "temp*_input"))
	for _, p := range paths {
		b, e := readText(p)
		if e != nil {
			continue
		}
		v, e := strconv.ParseFloat(strings.TrimSpace(b), 64)
		if e != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		label, _ := readText(strings.TrimSuffix(p, "_input") + "_label")
		name, _ := readText(filepath.Join(filepath.Dir(p), "name"))
		t.Sensors = append(t.Sensors, Temperature{strings.TrimSpace(name) + "/" + filepath.Base(p), strings.TrimSpace(label), v / 1000})
	}
	if len(t.Sensors) > 0 {
		t.Status = good(now)
	}
	return t
}
func readDisks(paths []string, now time.Time) []Disk {
	out := []Disk{}
	for _, p := range paths {
		d := Disk{Path: p, Status: good(now)}
		var s syscall.Statfs_t
		if e := syscall.Statfs(p, &s); e != nil {
			d.Status = bad("statfs failed")
		} else {
			d.Total = s.Blocks * uint64(s.Bsize)
			d.Used = (s.Blocks - s.Bfree) * uint64(s.Bsize)
			d.AvailableBytes = s.Bavail * uint64(s.Bsize)
			switch uint64(s.Type) {
			case 0x01021997:
				d.Filesystem = "9p"
			case 0xef53:
				d.Filesystem = "ext"
			case 0x01021994:
				d.Filesystem = "tmpfs"
			case 0x794c7630:
				d.Filesystem = "overlay"
			case 0x58465342:
				d.Filesystem = "xfs"
			case 0x9123683e:
				d.Filesystem = "btrfs"
			default:
				d.Filesystem = fmt.Sprintf("0x%x", s.Type)
			}
		}
		out = append(out, d)
	}
	return out
}
func systemLoop(ctx context.Context, c Config, cache *Cache) {
	var previous map[string]CPUTicks
	h := newRing[SystemPoint](c.HistorySeconds / c.SampleSeconds)
	periodic(ctx, time.Duration(c.SampleSeconds)*time.Second, func() {
		now := time.Now()
		s := SystemSnapshot{Status: good(now), CPU: CPU{Cores: map[string]*float64{}}, Load: []float64{}}
		text, e := readText(filepath.Join(c.ProcRoot, "stat"))
		ticks, _, pe := parseStat(text)
		if e != nil || pe != nil {
			s.Status = bad("cannot read CPU counters")
		} else {
			for k, v := range ticks {
				var usage *float64
				if p, ok := previous[k]; ok {
					usage = cpuUsage(p, v)
				}
				if k == "cpu" {
					s.CPU.Usage = usage
				} else {
					s.CPU.Cores[k] = usage
				}
			}
			previous = ticks
		}
		text, e = readText(filepath.Join(c.ProcRoot, "meminfo"))
		mem, me := parseMeminfo(text)
		if e != nil || me != nil {
			s.Status = bad("cannot read memory counters")
		}
		s.Memory = mem
		text, e = readText(filepath.Join(c.ProcRoot, "loadavg"))
		f := strings.Fields(text)
		if e != nil || len(f) < 3 {
			s.Status = bad("cannot read load average")
		} else {
			for _, v := range f[:3] {
				n, err := strconv.ParseFloat(v, 64)
				if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
					s.Status = bad("invalid load average")
					break
				}
				s.Load = append(s.Load, n)
			}
		}
		text, e = readText(filepath.Join(c.ProcRoot, "uptime"))
		f = strings.Fields(text)
		if e != nil || len(f) == 0 {
			s.Status = bad("cannot read uptime")
		} else {
			s.Uptime, e = strconv.ParseFloat(f[0], 64)
			if e != nil || math.IsNaN(s.Uptime) || math.IsInf(s.Uptime, 0) {
				s.Uptime = 0
				s.Status = bad("invalid uptime")
			}
		}
		s.Temperatures = readTemps(c.HwmonRoot, now)
		s.Disks = readDisks(c.DiskPaths, now)
		if s.Status.Available {
			h.add(SystemPoint{now.Unix(), s.CPU.Usage, mem.Used, mem.UsedPercent})
		}
		s.History = recentPoints(h.list(), now.Unix()-int64(c.HistorySeconds), func(p SystemPoint) int64 { return p.Time })
		cache.put("system", s)
		cache.metric("system", systemMetrics(s))
	})
}
func periodic(ctx context.Context, d time.Duration, f func()) {
	if ctx.Err() != nil {
		return
	}
	f()
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
}
