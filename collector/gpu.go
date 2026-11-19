package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const gpuQuery = "index,name,uuid,utilization.gpu,utilization.memory,memory.used,memory.total,power.draw,power.limit,temperature.gpu,fan.speed,clocks.current.sm,clocks.current.memory,pstate"

type Utilization struct {
	GPU    *float64 `json:"gpu"`
	Memory *float64 `json:"memory"`
}
type GPUMemory struct {
	Used  *float64 `json:"used"`
	Total *float64 `json:"total"`
}
type Power struct {
	Draw  *float64 `json:"draw"`
	Limit *float64 `json:"limit"`
}
type Clocks struct {
	SM  *float64 `json:"sm"`
	Mem *float64 `json:"mem"`
}
type GPUPoint struct {
	Time    int64    `json:"time"`
	Util    *float64 `json:"util"`
	MemUsed *float64 `json:"mem_used"`
	Power   *float64 `json:"power"`
	Temp    *float64 `json:"temp"`
}
type GPU struct {
	Index       int         `json:"index"`
	Name        string      `json:"name"`
	UUID        string      `json:"uuid"`
	UpdatedAt   int64       `json:"updated_at"`
	Utilization Utilization `json:"utilization"`
	Memory      GPUMemory   `json:"memory"`
	Power       Power       `json:"power"`
	Temperature *float64    `json:"temperature"`
	Fan         *float64    `json:"fan"`
	Clocks      Clocks      `json:"clocks"`
	Pstate      *string     `json:"pstate"`
	History     []GPUPoint  `json:"history"`
}
type ComputeApp struct {
	GPUUUID     string   `json:"gpu_uuid"`
	PID         int      `json:"pid"`
	ProcessName string   `json:"process_name"`
	UsedMemory  *float64 `json:"used_memory"`
}
type GPUProcesses struct {
	Status
	Items []ComputeApp `json:"items"`
}
type GPUSnapshot struct {
	Status
	GPUs      []GPU        `json:"gpus"`
	Processes GPUProcesses `json:"processes"`
}

func numeric(s string, scale float64) (*float64, error) {
	s = strings.TrimSpace(s)
	if s == "N/A" || s == "[N/A]" || strings.HasPrefix(s, "[Not Supported]") {
		return nil, nil
	}
	f := strings.Fields(s)
	if len(f) == 0 {
		return nil, errors.New("empty number")
	}
	n, e := strconv.ParseFloat(f[0], 64)
	if e != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return nil, errors.New("invalid number")
	}
	n *= scale
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return nil, errors.New("scaled number overflow")
	}
	return &n, nil
}
func parseGPULine(line string) (GPU, error) {
	f, e := csv.NewReader(strings.NewReader(line)).Read()
	if e != nil || len(f) != 14 {
		return GPU{}, errors.New("invalid GPU CSV row")
	}
	for i := range f {
		f[i] = strings.TrimSpace(f[i])
	}
	index, e := strconv.Atoi(f[0])
	if e != nil || index < 0 || f[2] == "" {
		return GPU{}, errors.New("invalid GPU index")
	}
	g := GPU{Index: index, Name: f[1], UUID: f[2], History: []GPUPoint{}}
	targets := []**float64{&g.Utilization.GPU, &g.Utilization.Memory, &g.Memory.Used, &g.Memory.Total, &g.Power.Draw, &g.Power.Limit, &g.Temperature, &g.Fan, &g.Clocks.SM, &g.Clocks.Mem}
	for i, p := range targets {
		scale := float64(1)
		if i == 2 || i == 3 {
			scale = 1024 * 1024
		}
		*p, e = numeric(f[i+3], scale)
		if e != nil {
			return GPU{}, errors.New("invalid GPU numeric field")
		}
	}
	if f[13] != "[N/A]" && f[13] != "N/A" {
		g.Pstate = &f[13]
	}
	return g, nil
}
func parseComputeApps(r io.Reader) ([]ComputeApp, error) {
	out := []ComputeApp{}
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1
	for {
		f, e := reader.Read()
		if e == io.EOF {
			return out, nil
		}
		if e != nil {
			return nil, e
		}
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		if len(f) > 0 && (f[0] == "pid" || f[0] == "gpu_uuid") {
			continue
		}
		if len(f) != 4 {
			return nil, errors.New("invalid compute-app CSV row")
		}
		pid, e := strconv.Atoi(f[1])
		if e != nil {
			return nil, errors.New("invalid compute-app PID")
		}
		mem, e := numeric(f[3], 1024*1024)
		if e != nil {
			return nil, e
		}
		out = append(out, ComputeApp{f[0], pid, f[2], mem})
	}
}
func nvidiaPath(configured string) string {
	if configured != "" {
		return configured
	}
	for _, p := range []string{"nvidia-smi", "/usr/lib/wsl/lib/nvidia-smi"} {
		if found, e := exec.LookPath(p); e == nil {
			return found
		}
	}
	return ""
}

type gpuService struct {
	mu        sync.Mutex
	snap      GPUSnapshot
	histories map[string]*Ring[GPUPoint]
	cache     *Cache
	config    Config
}

func (s *gpuService) publish() {
	cutoff := time.Now().Unix() - int64(s.config.HistorySeconds)
	for i := range s.snap.GPUs {
		g := &s.snap.GPUs[i]
		g.History = recentPoints(g.History, cutoff, func(p GPUPoint) int64 { return p.Time })
	}
	s.cache.put("gpu", s.snap)
	s.cache.metric("gpu", gpuMetrics(s.snap))
}
func (s *gpuService) failure() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap.Available = false
	s.snap.Stale = true
	s.snap.Error = "nvidia-smi unavailable, stopped, or invalid output; retrying"
	s.publish()
}
func (s *gpuService) update(g GPU) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	g.UpdatedAt = now.Unix()
	h := s.histories[g.UUID]
	if h == nil {
		h = newRing[GPUPoint](s.config.HistorySeconds / s.config.SampleSeconds)
		s.histories[g.UUID] = h
	}
	h.add(GPUPoint{now.Unix(), g.Utilization.GPU, g.Memory.Used, g.Power.Draw, g.Temperature})
	g.History = h.list()
	found := false
	fresh := s.snap.GPUs[:0]
	for _, old := range s.snap.GPUs {
		if old.UUID == g.UUID {
			fresh = append(fresh, g)
			found = true
		} else if now.Unix()-old.UpdatedAt <= int64(s.config.SampleSeconds*3) {
			fresh = append(fresh, old)
		} else {
			delete(s.histories, old.UUID)
		}
	}
	if !found {
		fresh = append(fresh, g)
	}
	s.snap.GPUs = fresh
	s.snap.Status = good(now)
	s.publish()
}
func gpuLoop(ctx context.Context, c Config, cache *Cache) {
	s := &gpuService{snap: GPUSnapshot{Status: bad("waiting for GPU stream"), GPUs: []GPU{}, Processes: GPUProcesses{Status: bad("waiting for compute query"), Items: []ComputeApp{}}}, histories: map[string]*Ring[GPUPoint]{}, cache: cache, config: c}
	s.publish()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		periodic(ctx, 10*time.Second, func() {
			path := nvidiaPath(c.NvidiaSMI)
			apps := GPUProcesses{Status: bad("compute query unavailable"), Items: []ComputeApp{}}
			if path != "" {
				qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				cmd := exec.CommandContext(qctx, path, "--query-compute-apps=gpu_uuid,pid,process_name,used_gpu_memory", "--format=csv,noheader,nounits")
				var output limitedBuffer
				cmd.Stdout = &output
				e := cmd.Run()
				cancel()
				if e == nil && !output.exceeded {
					items, err := parseComputeApps(strings.NewReader(output.String()))
					if err == nil {
						apps.Status = good(time.Now())
						apps.Items = items
					}
				}
			}
			s.mu.Lock()
			s.snap.Processes = apps
			s.publish()
			s.mu.Unlock()
		})
	}()
	defer wg.Wait()
	backoff := time.Second
	for ctx.Err() == nil {
		path := nvidiaPath(c.NvidiaSMI)
		started := time.Now()
		if path != "" {
			streamGPU(ctx, path, c.SampleSeconds, s.update)
		}
		if ctx.Err() != nil {
			return
		}
		s.failure()
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, 60*time.Second)
	}
}

// Limit subprocess output without allowing an unbounded buffer.
type limitedBuffer struct {
	strings.Builder
	exceeded bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.Len()+n > 1<<20 {
		b.exceeded = true
		return n, nil
	}
	_, _ = b.Builder.Write(p)
	return n, nil
}
func streamGPU(ctx context.Context, path string, seconds int, update func(GPU)) {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, path, "--query-gpu="+gpuQuery, "--format=csv,noheader,nounits", "-lms", strconv.Itoa(seconds*1000))
	pipe, e := cmd.StdoutPipe()
	if e != nil {
		return
	}
	if cmd.Start() != nil {
		return
	}
	lines := make(chan string, 32)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(lines)
		scanner := bufio.NewScanner(pipe)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-child.Done():
				return
			}
		}
	}()
	defer func() { cancel(); _ = pipe.Close(); _ = cmd.Wait(); <-done }()
	timer := time.NewTimer(time.Duration(seconds*3+5) * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case line, ok := <-lines:
			if !ok {
				return
			}
			g, e := parseGPULine(line)
			if e != nil {
				continue
			}
			update(g)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(time.Duration(seconds*3+5) * time.Second)
		}
	}
}
