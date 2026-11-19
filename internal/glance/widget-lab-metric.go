package glance

import (
	"context"
	"fmt"
	"html/template"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

var labMetricTemplate = mustParseTemplate("lab-metric.html", "widget-base.html", "lab-partials.html")

type labMetricWidget struct {
	widgetBase `yaml:",inline"`
	Key        string  `yaml:"id"`
	Source     string  `yaml:"source"`
	URL        string  `yaml:"url"`
	Display    string  `yaml:"display"`
	History    string  `yaml:"history"`
	Label      string  `yaml:"label"`
	Icon       string  `yaml:"icon"`
	GPUIndex   int     `yaml:"gpu-index"`
	Threshold  float64 `yaml:"threshold"`
	Warn       float64 `yaml:"warn"`
	MaxScale   float64 `yaml:"max"`

	Available   bool             `yaml:"-"`
	Stale       bool             `yaml:"-"`
	UpdatedAt   int64            `yaml:"-"`
	ErrMsg      string           `yaml:"-"`
	Hist        []labTimedSample `yaml:"-"`
	ring        labMetricRing
	lastCurveAt time.Time

	// Snapshot of latest parsed fields
	val       float64
	pct       float64
	valueText string
	unitText  string
	barText   string
	subText   string
	scaleText string
	peakFmt   string
	minScale  float64
	maxScale  float64
	hasTick   bool
	tickVal   float64
	tickPct   float64
	tickLbl   string
	tickTitle string
	fillLevel string
	gaugeFill string
	alert     bool
	tooltip   string
	cores     []labCoreBar
	coreSum   string
}

func normalizeLabMetricSource(src string) string {
	src = strings.TrimSpace(src)
	if prefix, path, ok := strings.Cut(src, ":"); ok && strings.EqualFold(prefix, "system.disk") {
		return "system.disk:" + path
	}
	s := strings.ToLower(src)
	switch s {
	case "gpu.mem", "gpu.memory":
		return "gpu.vram"
	case "gpu.temperature":
		return "gpu.temp"
	case "gpu.freq", "gpu.clocks":
		return "gpu.clock"
	case "system.mem", "system.ram", "sys.memory", "sys.mem", "sys.ram":
		return "system.memory"
	case "sys.cpu":
		return "system.cpu"
	case "sys.cores":
		return "system.cores"
	case "sys.load":
		return "system.load"
	case "sys.disk.c", "disk.c":
		return "system.disk.c"
	case "sys.disk.wsl", "disk.wsl":
		return "system.disk.wsl"
	default:
		return s
	}
}

func labMetricMetaForSource(src string) (defaultTitle, defaultLabel, defaultIcon, defaultURL string) {
	switch src {
	case "gpu.util":
		return "GPU 占用", "占用", "activity", "http://127.0.0.1:8002/api/gpu"
	case "gpu.vram":
		return "GPU 显存", "显存", "memory-stick", "http://127.0.0.1:8002/api/gpu"
	case "gpu.power":
		return "GPU 功耗", "功耗", "zap", "http://127.0.0.1:8002/api/gpu"
	case "gpu.temp":
		return "GPU 温度", "温度", "thermometer", "http://127.0.0.1:8002/api/gpu"
	case "gpu.clock":
		return "GPU 频率", "频率", "audio-waveform", "http://127.0.0.1:8002/api/gpu"
	case "system.cpu":
		return "CPU 监控", "CPU", "cpu", "http://127.0.0.1:8002/api/system"
	case "system.cores":
		return "每核负载", "每核", "grid-3x3", "http://127.0.0.1:8002/api/system"
	case "system.memory":
		return "内存", "内存", "memory-stick", "http://127.0.0.1:8002/api/system"
	case "system.load":
		return "系统负载", "负载", "gauge", "http://127.0.0.1:8002/api/system"
	case "system.disk.c":
		return "C 盘", "C 盘", "hard-drive", "http://127.0.0.1:8002/api/system"
	case "system.disk.wsl":
		return "系统盘", "系统盘", "hard-drive", "http://127.0.0.1:8002/api/system"
	default:
		if strings.HasPrefix(src, "system.disk:") {
			p := strings.TrimPrefix(src, "system.disk:")
			return "磁盘 " + p, p, "hard-drive", "http://127.0.0.1:8002/api/system"
		}
		if strings.HasPrefix(src, "usage.") {
			parts := strings.Split(src, ".")
			kind := "claude"
			if len(parts) > 1 {
				kind = parts[1]
			}
			lbl := formatAgentKind(kind) + " 额度"
			if len(parts) > 2 {
				switch parts[2] {
				case "5h", "five_hour", "session":
					lbl = formatAgentKind(kind) + " 5h"
				case "weekly", "week", "7d":
					lbl = formatAgentKind(kind) + " 每周"
				}
			}
			return lbl, lbl, labAgentIconName(kind), "http://127.0.0.1:8002/api/usage"
		}
		return "单指标", "指标", "gauge", "http://127.0.0.1:8002/api/gpu"
	}
}

func (w *labMetricWidget) defaultLabKey() string {
	src := normalizeLabMetricSource(w.Source)
	if src == "" {
		return "metric"
	}
	r := strings.NewReplacer(".", "-", ":", "-", "/", "-")
	slug := strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			return c
		}
		return '-'
	}, r.Replace(strings.ToLower(src)))
	slug = strings.Trim(slug, "-")
	if len(slug) > 36 {
		slug = slug[:36]
	}
	return "metric-" + slug
}

func (w *labMetricWidget) getLabKey() string  { return w.Key }
func (w *labMetricWidget) setLabKey(k string) { w.Key = k }

func (w *labMetricWidget) initialize() error {
	w.Source = normalizeLabMetricSource(w.Source)
	if w.Source == "" {
		w.Source = "gpu.vram"
	}
	defTitle, defLabel, defIcon, defURL := labMetricMetaForSource(w.Source)
	defCache := 1 * time.Second
	if strings.HasPrefix(w.Source, "usage.") {
		defCache = 15 * time.Second
	}
	w.withTitle(defTitle).withCacheDuration(defCache)
	if w.Label == "" {
		w.Label = defLabel
	}
	if w.Icon == "" {
		w.Icon = defIcon
	}
	if w.URL == "" {
		w.URL = defURL
	}
	if w.Display == "" {
		w.Display = "bar"
	}
	return nil
}

func (w *labMetricWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	res, _, err := fetchLabCollectorJSON(ctx, w.URL, 3*time.Second)
	if err != nil || !res.Get("available").Bool() {
		w.Available = false
		w.ErrMsg = "指标数据暂不可用"
		return
	}

	w.Available = true
	w.ErrMsg = ""
	w.Stale = res.Get("stale").Bool()
	ts := res.Get("updated_at").Int()
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	w.UpdatedAt = ts

	switch {
	case strings.HasPrefix(w.Source, "gpu."):
		w.updateFromGPU(res, ts)
	case strings.HasPrefix(w.Source, "system."):
		w.updateFromSystem(res, ts)
	case strings.HasPrefix(w.Source, "usage."):
		w.updateFromUsage(res, ts)
	default:
		w.Available = false
		w.ErrMsg = fmt.Sprintf("未知指标源: %s", w.Source)
	}
}

func (w *labMetricWidget) updateFromGPU(res gjson.Result, ts int64) {
	gpus := res.Get("gpus").Array()
	if len(gpus) == 0 {
		w.Available = false
		w.ErrMsg = "未检测到 GPU"
		return
	}
	var g gjson.Result
	for _, candidate := range gpus {
		if candidate.Get("index").Int() == int64(w.GPUIndex) {
			g = candidate
			break
		}
	}
	if !g.Exists() {
		w.Available = false
		w.ErrMsg = "未找到对应 GPU"
		return
	}
	fields := map[string]string{"gpu.util": "utilization.gpu", "gpu.vram": "memory.used", "gpu.power": "power.draw", "gpu.temp": "temperature", "gpu.clock": "clocks.sm"}
	if g.Get(fields[w.Source]).Type != gjson.Number {
		w.Available = false
		w.ErrMsg = "GPU 指标暂不可用"
		return
	}
	const giB = 1073741824.0
	const miB = 1048576.0
	refreshCurves := w.lastCurveAt.IsZero() || time.Since(w.lastCurveAt) >= labCurveCacheInterval || len(w.Hist) == 0
	var histArr []gjson.Result
	if refreshCurves {
		w.lastCurveAt = time.Now()
		histArr = g.Get("history").Array()
	}

	switch w.Source {
	case "gpu.util":
		u := g.Get("utilization.gpu").Float()
		um := g.Get("utilization.memory").Int()
		w.val = u
		w.pct = clampPct(u)
		w.valueText = fmt.Sprintf("%.0f", u)
		w.unitText = "%"
		w.barText = fmt.Sprintf("%.0f%% · 显存控 %d%%", u, um)
		w.subText = fmt.Sprintf("显存控 %d%%", um)
		w.scaleText = "0–100%"
		w.minScale, w.maxScale = 0, 100
		w.peakFmt = "峰值 %.0f%%"
		w.hasTick = w.Threshold > 0 && w.Threshold < 100
		w.tickVal = w.Threshold
		w.tickPct = w.Threshold
		w.fillLevel, w.gaugeFill = "neutral", "accent"
		w.alert = w.hasTick && u >= w.Threshold
		if w.alert {
			w.fillLevel, w.gaugeFill = "alert", "alert"
		}
		if refreshCurves {
			h := make([]labTimedSample, 0, len(histArr))
			for _, pt := range histArr {
				h = append(h, labTimedSample{Time: pt.Get("time").Int(), Value: pt.Get("util").Float()})
			}
			w.Hist = h
		}

	case "gpu.vram":
		usedB := g.Get("memory.used").Float()
		totalB := g.Get("memory.total").Float()
		if totalB <= 0 {
			totalB = 8 * giB
		}
		usedGB := usedB / giB
		totalGB := totalB / giB
		pct := clampPct((usedB / totalB) * 100.0)
		thr := w.Threshold
		if thr <= 0 {
			thr = totalGB * 0.95
		}
		warnThr := w.Warn
		if warnThr <= 0 {
			warnThr = thr - 0.8
		}
		w.val = usedGB
		w.pct = pct
		w.valueText = fmt.Sprintf("%.2f", usedGB)
		w.unitText = " GB"
		w.barText = fmt.Sprintf("%d / %d MiB (%.0f%%)", int(math.Round(usedB/miB)), int(math.Round(totalB/miB)), pct)
		w.subText = fmt.Sprintf("%.0f%% · 上限 %.1fG", pct, thr)
		w.scaleText = fmt.Sprintf("0–%.0f GB", totalGB)
		w.minScale, w.maxScale = 0, totalGB
		w.peakFmt = "峰值 %.1fG"
		w.hasTick = true
		w.tickVal = thr
		w.tickPct = clampPct((thr / totalGB) * 100.0)
		w.tickLbl = fmt.Sprintf("<%.1fG", thr)
		w.tickTitle = fmt.Sprintf("显存上限 %.1f GB", thr)
		w.alert = usedGB > thr
		if w.alert {
			w.fillLevel, w.gaugeFill = "alert", "alert"
		} else if usedGB > warnThr {
			w.fillLevel, w.gaugeFill = "warn", "warn"
		} else {
			w.fillLevel, w.gaugeFill = "accent", "accent"
		}
		if refreshCurves {
			h := make([]labTimedSample, 0, len(histArr))
			for _, pt := range histArr {
				h = append(h, labTimedSample{Time: pt.Get("time").Int(), Value: pt.Get("mem_used").Float() / giB})
			}
			w.Hist = h
		}

	case "gpu.power":
		draw := g.Get("power.draw").Float()
		lim := w.MaxScale
		if lim <= 0 {
			lim = 140.0
		}
		if lr := g.Get("power.limit"); w.MaxScale <= 0 && lr.Type == gjson.Number && lr.Float() > 0 {
			lim = lr.Float()
		}
		pct := clampPct((draw / lim) * 100.0)
		w.val = draw
		w.pct = pct
		w.valueText = fmt.Sprintf("%.1f", draw)
		w.unitText = " W"
		w.barText = fmt.Sprintf("%.1f / %.0f W (%.0f%%)", draw, lim, pct)
		w.subText = fmt.Sprintf("上限 %.0f W (%.0f%%)", lim, pct)
		w.scaleText = fmt.Sprintf("0–%.0f W", lim)
		w.minScale, w.maxScale = 0, lim
		w.peakFmt = "峰值 %.0fW"
		w.hasTick = w.Threshold > 0 && w.Threshold < lim
		w.tickVal = w.Threshold
		w.tickPct = clampPct((w.Threshold / lim) * 100.0)
		w.fillLevel, w.gaugeFill = "neutral", "accent"
		w.alert = w.hasTick && draw >= w.Threshold
		if w.alert {
			w.fillLevel, w.gaugeFill = "alert", "alert"
		}
		if refreshCurves {
			h := make([]labTimedSample, 0, len(histArr))
			for _, pt := range histArr {
				h = append(h, labTimedSample{Time: pt.Get("time").Int(), Value: pt.Get("power").Float()})
			}
			w.Hist = h
		}

	case "gpu.temp":
		temp := g.Get("temperature").Float()
		thr := w.Threshold
		if thr <= 0 {
			thr = 80
		}
		warnThr := w.Warn
		if warnThr <= 0 {
			warnThr = thr - 8
		}
		w.val = temp
		w.pct = clampPct(temp)
		w.valueText = fmt.Sprintf("%.0f", temp)
		w.unitText = "°C"
		w.barText = fmt.Sprintf("%.0f°C / 阈值 %.0f°", temp, thr)
		w.subText = fmt.Sprintf("阈值 %.0f°C", thr)
		w.scaleText = "0–100°C"
		w.minScale, w.maxScale = 0, 100
		w.peakFmt = "峰值 %.0f°"
		w.hasTick = true
		w.tickVal = thr
		w.tickPct = clampPct(thr)
		w.tickLbl = fmt.Sprintf("<%.0f°C", thr)
		w.tickTitle = fmt.Sprintf("高温阈值 %.0f°C", thr)
		w.alert = temp >= thr
		if w.alert {
			w.fillLevel, w.gaugeFill = "alert", "alert"
		} else if temp >= warnThr {
			w.fillLevel, w.gaugeFill = "warn", "warn"
		} else {
			w.fillLevel, w.gaugeFill = "neutral", "accent"
		}
		if refreshCurves {
			h := make([]labTimedSample, 0, len(histArr))
			for _, pt := range histArr {
				h = append(h, labTimedSample{Time: pt.Get("time").Int(), Value: pt.Get("temp").Float()})
			}
			w.Hist = h
		}

	case "gpu.clock":
		sm := g.Get("clocks.sm").Float()
		mem := g.Get("clocks.mem").Int()
		maxSM := w.MaxScale
		if maxSM <= 0 {
			maxSM = 2600
		}
		pct := clampPct((sm / maxSM) * 100.0)
		w.ring.Push(ts, sm)
		w.val = sm
		w.pct = pct
		w.valueText = fmt.Sprintf("%.0f", sm)
		w.unitText = " MHz"
		w.barText = fmt.Sprintf("SM %.0f / 显存 %d MHz", sm, mem)
		w.subText = fmt.Sprintf("显存 %d MHz", mem)
		w.scaleText = fmt.Sprintf("0–%.0f MHz", maxSM)
		w.minScale, w.maxScale = 0, maxSM
		w.peakFmt = "峰值 %.0f MHz"
		w.hasTick = false
		w.fillLevel, w.gaugeFill = "neutral", "accent"
		w.alert = false
		w.Hist = w.ring.Snapshot()
	}
}

func (w *labMetricWidget) updateFromSystem(res gjson.Result, ts int64) {
	const giB = 1073741824.0
	refreshCurves := w.lastCurveAt.IsZero() || time.Since(w.lastCurveAt) >= labCurveCacheInterval || len(w.Hist) == 0
	var histArr []gjson.Result
	if refreshCurves && (w.Source == "system.cpu" || w.Source == "system.memory") {
		w.lastCurveAt = time.Now()
		histArr = res.Get("history").Array()
	}

	switch {
	case w.Source == "system.cpu":
		if res.Get("cpu.usage_percent").Type != gjson.Number {
			w.Available = false
			return
		}
		u := res.Get("cpu.usage_percent").Float()
		thr := w.Threshold
		if thr <= 0 {
			thr = 85
		}
		w.val = u
		w.pct = clampPct(u)
		w.valueText = fmt.Sprintf("%.1f", u)
		w.unitText = "%"
		w.barText = fmt.Sprintf("%.1f%%", u)
		w.subText = fmt.Sprintf("警戒 %.0f%%", thr)
		w.scaleText = "0–100%"
		w.minScale, w.maxScale = 0, 100
		w.peakFmt = "峰值 %.0f%%"
		w.hasTick = true
		w.tickVal = thr
		w.tickPct = thr
		w.tickLbl = fmt.Sprintf("%.0f%%", thr)
		w.tickTitle = fmt.Sprintf("CPU 警戒 %.0f%%", thr)
		w.alert = u >= thr
		if w.alert {
			w.fillLevel, w.gaugeFill = "alert", "alert"
		} else if u >= thr-15 {
			w.fillLevel, w.gaugeFill = "warn", "warn"
		} else {
			w.fillLevel, w.gaugeFill = "neutral", "accent"
		}
		if refreshCurves {
			h := make([]labTimedSample, 0, len(histArr))
			for _, pt := range histArr {
				if c := pt.Get("cpu"); c.Exists() && c.Type != gjson.Null {
					h = append(h, labTimedSample{Time: pt.Get("time").Int(), Value: c.Float()})
				}
			}
			w.Hist = h
		}

	case w.Source == "system.cores":
		coresMap := res.Get("cpu.cores").Map()
		if len(coresMap) == 0 {
			w.Available = false
			return
		}
		cores := make([]labCoreBar, 0, len(coresMap))
		maxIdx, active := 0, 0
		maxVal := 0.0
		for name, val := range coresMap {
			idx := 0
			if m := coreIndexPattern.FindStringSubmatch(name); len(m) > 1 {
				idx, _ = strconv.Atoi(m[1])
			}
			u := val.Float()
			if u > maxVal {
				maxVal = u
				maxIdx = idx
			}
			if u >= 10 {
				active++
			}
			cores = append(cores, labCoreBar{
				Index:     idx,
				Name:      name,
				Usage:     u,
				Pct:       clampPct(u),
				Busy:      u >= 50.0,
				HeatLevel: labCoreHeatLevel(u),
			})
		}
		sort.Slice(cores, func(i, j int) bool { return cores[i].Index < cores[j].Index })
		w.cores = cores
		w.coreSum = fmt.Sprintf("最高 #%d %.1f%% · 活跃 %d/%d", maxIdx, maxVal, active, len(cores))
		w.val = maxVal
		w.pct = clampPct(maxVal)
		w.valueText = fmt.Sprintf("%.0f", maxVal)
		w.unitText = "%"
		w.subText = fmt.Sprintf("最高 cpu%d · 活跃 %d/%d 核", maxIdx, active, len(cores))
		w.scaleText = "0–100%"
		w.minScale, w.maxScale = 0, 100
		w.peakFmt = "峰值 %.0f%%"
		w.fillLevel, w.gaugeFill = ternary(maxVal >= 90, "warn", "accent"), "accent"
		w.ring.Push(ts, maxVal)
		w.Hist = w.ring.Snapshot()

	case w.Source == "system.memory":
		totalGB := res.Get("memory.total").Float() / giB
		usedGB := res.Get("memory.used").Float() / giB
		availGB := res.Get("memory.available").Float() / giB
		pct := clampPct(res.Get("memory.used_percent").Float())
		thr := w.Threshold
		if thr <= 0 {
			thr = 85
		}
		w.val = pct
		w.pct = pct
		w.valueText = fmt.Sprintf("%.1f", usedGB)
		w.unitText = " GB"
		w.barText = fmt.Sprintf("可用 %.1fG / %.0fG (%.0f%%)", availGB, totalGB, pct)
		w.subText = fmt.Sprintf("%.0f%% · 可用 %.1fG", pct, availGB)
		if swap := res.Get("memory.swap_total").Float(); swap > 0 {
			w.subText += fmt.Sprintf(" · Swap %.1f / %.1fG", res.Get("memory.swap_used").Float()/giB, swap/giB)
		} else {
			w.subText += " · 无 Swap"
		}
		w.scaleText = fmt.Sprintf("0–%.0f GB", totalGB)
		w.minScale, w.maxScale = 0, 100
		w.peakFmt = "峰值 %.0f%%"
		w.hasTick = true
		w.tickVal = thr
		w.tickPct = thr
		w.tickLbl = fmt.Sprintf("%.0f%%", thr)
		w.tickTitle = fmt.Sprintf("内存警戒 %.0f%%", thr)
		w.alert = pct >= thr
		if w.alert {
			w.fillLevel, w.gaugeFill = "alert", "alert"
		} else if usedGB >= 6.0 {
			w.fillLevel, w.gaugeFill = "warn", "warn"
		} else {
			w.fillLevel, w.gaugeFill = "accent", "accent"
		}
		if refreshCurves {
			h := make([]labTimedSample, 0, len(histArr))
			for _, pt := range histArr {
				if m := pt.Get("mem_percent"); m.Exists() && m.Type != gjson.Null {
					h = append(h, labTimedSample{Time: pt.Get("time").Int(), Value: m.Float()})
				}
			}
			w.Hist = h
		}

	case w.Source == "system.load":
		loadArr := res.Get("load").Array()
		var l1, l5, l15 float64
		if len(loadArr) > 0 {
			l1 = loadArr[0].Float()
		}
		if len(loadArr) > 1 {
			l5 = loadArr[1].Float()
		}
		if len(loadArr) > 2 {
			l15 = loadArr[2].Float()
		}
		coreCnt := float64(len(res.Get("cpu.cores").Map()))
		if coreCnt <= 0 {
			coreCnt = 16
		}
		thr := w.Threshold
		if thr <= 0 {
			thr = coreCnt * 0.75
		}
		maxS := w.MaxScale
		if maxS <= 0 {
			maxS = coreCnt
		}
		w.ring.Push(ts, l1)
		w.val = l1
		w.pct = clampPct((l1 / maxS) * 100.0)
		w.valueText = fmt.Sprintf("%.2f", l1)
		w.unitText = ""
		w.barText = fmt.Sprintf("%.2f / %.2f / %.2f (1/5/15m)", l1, l5, l15)
		w.subText = fmt.Sprintf("5m %.2f · 15m %.2f", l5, l15)
		w.scaleText = fmt.Sprintf("0–%.0f", maxS)
		w.minScale, w.maxScale = 0, maxS
		w.peakFmt = "峰值 %.2f"
		w.hasTick = thr > 0 && thr < maxS
		w.tickVal = thr
		w.tickPct = clampPct((thr / maxS) * 100.0)
		w.tickLbl = fmt.Sprintf("%.0f", thr)
		w.tickTitle = fmt.Sprintf("负载警戒 %.1f", thr)
		w.alert = l1 >= maxS
		if w.alert {
			w.fillLevel, w.gaugeFill = "alert", "alert"
		} else if l1 >= thr {
			w.fillLevel, w.gaugeFill = "warn", "warn"
		} else {
			w.fillLevel, w.gaugeFill = "neutral", "accent"
		}
		w.Hist = w.ring.Snapshot()

	case w.Source == "system.disk.c" || w.Source == "system.disk.wsl" || strings.HasPrefix(w.Source, "system.disk:"):
		wantC := w.Source == "system.disk.c"
		wantPath := ""
		if strings.HasPrefix(w.Source, "system.disk:") {
			wantPath = strings.TrimPrefix(w.Source, "system.disk:")
		}
		var matched gjson.Result
		for _, d := range res.Get("disks").Array() {
			p := d.Get("path").String()
			isC := strings.EqualFold(p, "/mnt/c")
			if wantPath != "" && p == wantPath {
				matched = d
				break
			}
			if wantPath == "" && ((wantC && isC) || (!wantC && !isC)) {
				matched = d
				break
			}
		}
		if !matched.Exists() || matched.Get("available").Type == gjson.False || matched.Get("total").Float() <= 0 {
			w.Available = false
			w.ErrMsg = "未找到对应磁盘"
			return
		}
		totalGB := matched.Get("total").Float() / giB
		freeGB := matched.Get("available_bytes").Float() / giB
		usedPct := clampPct(((totalGB - freeGB) / totalGB) * 100.0)
		w.ring.Push(ts, usedPct)
		w.val = usedPct
		w.pct = usedPct
		w.valueText = fmt.Sprintf("%.0f", freeGB)
		w.unitText = "G 剩"
		w.barText = fmt.Sprintf("剩 %.0f / %.0fG (%.0f%%)", freeGB, totalGB, usedPct)
		w.subText = fmt.Sprintf("已用 %.0f%% / %.0fG", usedPct, totalGB)
		w.scaleText = fmt.Sprintf("总 %.0fG", totalGB)
		w.minScale, w.maxScale = 0, 100
		w.peakFmt = "峰值 %.0f%%"
		if strings.EqualFold(matched.Get("path").String(), "/mnt/c") {
			warnFree := w.Threshold
			if warnFree <= 0 {
				warnFree = 30
			}
			w.hasTick = totalGB > warnFree
			w.tickPct = clampPct(((totalGB - warnFree) / totalGB) * 100.0)
			w.tickVal = w.tickPct
			w.tickLbl = fmt.Sprintf("剩>%.0fG", warnFree)
			w.tickTitle = fmt.Sprintf("剩余 %.0f GB 警戒线", warnFree)
			w.alert = freeGB < warnFree
		} else {
			w.hasTick = false
			w.alert = usedPct >= 90
		}
		if w.alert {
			w.fillLevel, w.gaugeFill = "alert", "alert"
		} else if usedPct >= 80 {
			w.fillLevel, w.gaugeFill = "warn", "warn"
		} else {
			w.fillLevel, w.gaugeFill = "neutral", "accent"
		}
		w.tooltip = fmt.Sprintf("%s (%s)", matched.Get("path").String(), matched.Get("filesystem").String())
		w.Hist = w.ring.Snapshot()
	default:
		w.Available = false
		w.ErrMsg = "未知系统指标"
	}
}

func (w *labMetricWidget) updateFromUsage(res gjson.Result, ts int64) {
	parts := strings.Split(w.Source, ".")
	if len(parts) < 2 {
		w.Available = false
		w.ErrMsg = "无效额度源"
		return
	}
	kind := parts[1]
	winWant := "5h"
	if len(parts) >= 3 {
		winWant = parts[2]
	}
	windowKey, label := "five_hour", "5 小时窗口"
	switch winWant {
	case "weekly", "week", "7d":
		windowKey, label = "weekly", "每周窗口"
	case "5h", "five_hour", "session":
	default:
		w.Available = false
		w.ErrMsg = "未知额度窗口"
		return
	}
	provider := res.Get(kind)
	chosen := extractUsageWindow(provider.Get(windowKey), label)
	if !chosen.Available {
		for _, window := range provider.Get("windows").Array() {
			windowLabel := strings.ToLower(window.Get("label").String())
			if kind == "agy" && !strings.HasPrefix(windowLabel, "gemini ") && windowLabel != "gemini models" {
				continue
			}
			if kind != "agy" && window.Get("extra").Bool() {
				continue
			}
			minutes := window.Get("window_minutes").Int()
			if windowKey == "weekly" && minutes == 10080 || windowKey == "five_hour" && minutes == 300 {
				chosen = extractUsageWindow(window, label)
				break
			}
		}
	}
	if !chosen.Available {
		w.Available = false
		w.ErrMsg = formatAgentKind(kind) + " 额度暂不可用"
		return
	}
	w.Stale = provider.Get("stale").Bool()
	if sample := provider.Get("updated_at").Int(); sample > 0 {
		ts = sample
	}

	thr := w.Threshold
	if thr <= 0 {
		thr = 90
	}
	warnThr := w.Warn
	if warnThr <= 0 {
		warnThr = 75
	}

	w.ring.Push(ts, chosen.UsedPct)
	w.val = chosen.UsedPct
	w.pct = chosen.UsedPct
	w.valueText = fmt.Sprintf("%.0f", chosen.UsedPct)
	w.unitText = "%"
	w.barText = fmt.Sprintf("已用 %s · %s", chosen.PctText, chosen.ResetText)
	w.subText = chosen.ResetText
	w.scaleText = "0–100%"
	w.minScale, w.maxScale = 0, 100
	w.peakFmt = "峰值 %.0f%%"
	w.hasTick = true
	w.tickVal = thr
	w.tickPct = thr
	w.tickLbl = fmt.Sprintf("%.0f%%", thr)
	w.tickTitle = fmt.Sprintf("高用量警戒 %.0f%%", thr)
	w.alert = chosen.UsedPct >= thr
	if w.alert {
		w.fillLevel, w.gaugeFill = "alert", "alert"
	} else if chosen.UsedPct >= warnThr {
		w.fillLevel, w.gaugeFill = "warn", "warn"
	} else {
		w.fillLevel, w.gaugeFill = "accent", "accent"
	}
	w.Hist = w.ring.Snapshot()
}

type labMetricViewModel struct {
	labViewHeader
	Available   bool
	Stale       bool
	ErrMsg      string
	DisplayMode string
	Item        labMetricItem
}

func buildMetricSummary(w *labMetricWidget) template.HTML {
	if !w.Available {
		return template.HTML(labSummarySpan("lab-text-alert", "暂不可用"))
	}
	cls := ""
	switch w.fillLevel {
	case "alert":
		cls = "lab-text-alert"
	case "warn":
		cls = "lab-text-warn"
	}
	return template.HTML(labSummarySpan(cls, w.valueText+w.unitText))
}

func (w *labMetricWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	key := w.Key
	if key == "" {
		key = w.defaultLabKey()
	}
	allowed := []string{"bar", "graph", "gauge", "text"}
	if w.Source == "system.cores" {
		allowed = []string{"bar", "heatmap", "text", "graph"}
	}
	spec := labWidgetViewSpec{
		WidgetID:        w.GetID(),
		WidgetKey:       key,
		Title:           w.Title,
		AllowedModes:    allowed,
		DefaultMode:     "bar",
		YAMLDisplay:     w.Display,
		YAMLHistory:     w.History,
		SupportsHistory: true,
	}
	resolved := resolveLabWidgetView(spec, prefs)

	vals, _, peak, span := sliceLabSamples(w.Hist, resolved.HistoryDur)
	if len(vals) == 0 && w.Available {
		vals = []float64{w.val}
		peak = w.val
	}
	peakStr := ""
	if w.peakFmt != "" {
		peakStr = fmt.Sprintf(w.peakFmt, peak)
	}
	tickForSpark := 0.0
	if w.hasTick {
		tickForSpark = w.tickVal
	}
	sp := buildLabSparkline(w.Label, w.valueText+w.unitText, peakStr, w.scaleText, vals, w.minScale, w.maxScale, tickForSpark, w.tickLbl, w.alert)
	sp.Icon = w.Icon

	itemKey := w.Source
	if w.Source == "system.cores" {
		itemKey = "cores"
	}
	item := labMetricItem{
		Key:          itemKey,
		PartID:       "metric-" + key,
		Label:        w.Label,
		ShortLabel:   w.Label,
		Icon:         w.Icon,
		Mode:         resolved.Display,
		IsBtop:       !strings.HasPrefix(w.Source, "usage."),
		FullWidth:    true,
		ValueText:    w.valueText,
		UnitText:     w.unitText,
		BarValueText: w.barText,
		SubText:      w.subText,
		Pct:          w.pct,
		FillLevel:    w.fillLevel,
		HasTick:      w.hasTick,
		TickPct:      w.tickPct,
		TickTitle:    w.tickTitle,
		Spark:        sp,
		Gauge:        buildLabGauge(w.pct, w.gaugeFill, w.hasTick, w.tickPct, w.tickTitle),
		Cores:        w.cores,
		CoreSummary:  w.coreSum,
		HistorySpan:  span,
		Tooltip:      w.tooltip,
	}

	vm := labMetricViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(w.Icon, "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildMetricSummary(w),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		Available:   w.Available,
		Stale:       w.Stale,
		ErrMsg:      w.ErrMsg,
		DisplayMode: resolved.Display,
		Item:        item,
	}
	return executeTemplateIsolated(labMetricTemplate, vm)
}

func (w *labMetricWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}
