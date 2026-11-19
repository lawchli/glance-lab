package glance

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

var (
	labGPUTemplate         = mustParseTemplate("lab-gpu.html", "widget-base.html", "lab-partials.html")
	labSystemTemplate      = mustParseTemplate("lab-system.html", "widget-base.html", "lab-partials.html")
	labAgentsTemplate      = mustParseTemplate("lab-agents.html", "widget-base.html")
	labUsageTemplate       = mustParseTemplate("lab-usage.html", "widget-base.html", "lab-partials.html")
	labTmuxTemplate        = mustParseTemplate("lab-tmux.html", "widget-base.html")
	labServicesTemplate    = mustParseTemplate("lab-services.html", "widget-base.html")
	labTensorboardTemplate = mustParseTemplate("lab-tensorboard.html", "widget-base.html")
)

var (
	ansiEscapePattern    = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	coreIndexPattern     = regexp.MustCompile(`(\d+)`)
	agyDisplayWordRegexp = regexp.MustCompile(`(?i)\bagy\b`)
	labTmuxSessionRe     = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	labTmuxPaneRe        = regexp.MustCompile(`^\d{1,3}\.\d{1,3}$`)
)

func stripANSI(s string) string {
	return ansiEscapePattern.ReplaceAllString(s, "")
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func fetchLabCollectorJSON(ctx context.Context, endpoint string, timeout time.Duration) (gjson.Result, int, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return gjson.Result{}, 0, err
	}

	resp, err := defaultHTTPClient.Do(req)
	if err != nil {
		return gjson.Result{}, 0, err
	}
	defer resp.Body.Close()

	body, err := readAllLimited(resp.Body, defaultMaxResponseBodyLength)
	if err != nil {
		return gjson.Result{}, resp.StatusCode, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return gjson.Result{}, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	text := strings.TrimSpace(string(body))
	if !gjson.Valid(text) {
		return gjson.Result{}, resp.StatusCode, fmt.Errorf("invalid JSON")
	}

	return gjson.Parse(text), resp.StatusCode, nil
}

func formatDurationCN(seconds int64) string {
	if seconds < 0 {
		seconds = -seconds
	}
	if seconds < 60 {
		return fmt.Sprintf("%d秒", seconds)
	}
	mins := seconds / 60
	if mins < 60 {
		return fmt.Sprintf("%d分", mins)
	}
	hours := mins / 60
	remMins := mins % 60
	if hours < 24 {
		if remMins == 0 || hours >= 10 {
			return fmt.Sprintf("%d小时", hours)
		}
		return fmt.Sprintf("%d小时%d分", hours, remMins)
	}
	days := hours / 24
	remHours := hours % 24
	if remHours == 0 {
		return fmt.Sprintf("%d天", days)
	}
	return fmt.Sprintf("%d天%d小时", days, remHours)
}

func formatRelativeTimeCN(unixSec int64) string {
	if unixSec <= 0 {
		return "--"
	}
	now := time.Now().Unix()
	delta := now - unixSec
	if delta < 0 {
		delta = -delta
		if delta < 60 {
			return "即将"
		}
		return formatDurationCN(delta) + "后"
	}
	if delta < 45 {
		return "刚刚"
	}
	if delta < 3600 {
		return fmt.Sprintf("%d分钟前", delta/60)
	}
	if delta < 86400 {
		return fmt.Sprintf("%d小时前", delta/3600)
	}
	return fmt.Sprintf("%d天前", delta/86400)
}

func formatBytesShort(b float64) string {
	if b <= 0 {
		return "0 B"
	}
	const (
		kb = 1024.0
		mb = kb * 1024.0
		gb = mb * 1024.0
	)
	if b >= gb {
		return fmt.Sprintf("%.1f GB", b/gb)
	}
	if b >= mb {
		return fmt.Sprintf("%.1f MB", b/mb)
	}
	if b >= kb {
		return fmt.Sprintf("%.0f KB", b/kb)
	}
	return fmt.Sprintf("%.0f B", b)
}

type labSparkline struct {
	Label        string
	Icon         string
	CurrentText  string
	PeakText     string
	MinText      string
	ScaleText    string
	LinePath     string
	AreaPath     string
	HasThreshold bool
	ThresholdY   float64
	ThresholdLbl string
	LastX        float64
	LastY        float64
	HasData      bool
	SinglePoint  bool
	Alert        bool
}

func buildLabSparkline(
	label, currentText, peakText, scaleText string,
	values []float64,
	minScale, maxScale float64,
	thresholdVal float64,
	thresholdLbl string,
	alert bool,
) labSparkline {
	return buildLabSparklineAt(label, currentText, peakText, scaleText, values, nil, minScale, maxScale, thresholdVal, thresholdLbl, alert)
}

func buildLabSparklineAt(
	label, currentText, peakText, scaleText string,
	values, positions []float64,
	minScale, maxScale, thresholdVal float64,
	thresholdLbl string,
	alert bool,
) labSparkline {
	const (
		width  = 240.0
		height = 42.0
		padTop = 3.0
		padBot = 2.0
	)
	usableH := height - padTop - padBot

	sp := labSparkline{
		Label:        label,
		CurrentText:  currentText,
		PeakText:     peakText,
		ScaleText:    scaleText,
		ThresholdLbl: thresholdLbl,
		Alert:        alert,
	}

	if maxScale <= minScale {
		maxScale = minScale + 1
	}

	valToY := func(v float64) float64 {
		norm := (v - minScale) / (maxScale - minScale)
		if norm < 0 {
			norm = 0
		}
		if norm > 1 {
			norm = 1
		}
		return padTop + (1.0-norm)*usableH
	}

	if thresholdVal > minScale && thresholdVal < maxScale {
		sp.HasThreshold = true
		sp.ThresholdY = valToY(thresholdVal)
	}

	if len(values) == 0 {
		return sp
	}

	// Downsample to at most 96 buckets while preserving peaks in each bucket
	const maxPoints = 96
	pts := values
	if len(positions) != len(values) {
		positions = nil
	}
	if positions == nil && len(values) > maxPoints {
		pts = make([]float64, 0, maxPoints)
		bucketSize := float64(len(values)) / float64(maxPoints)
		for i := 0; i < maxPoints; i++ {
			start := int(math.Floor(float64(i) * bucketSize))
			end := int(math.Floor(float64(i+1) * bucketSize))
			if end <= start {
				end = start + 1
			}
			if end > len(values) {
				end = len(values)
			}
			// Use max in bucket so transient spikes remain visible
			bMax := values[start]
			for j := start + 1; j < end; j++ {
				if values[j] > bMax {
					bMax = values[j]
				}
			}
			pts = append(pts, bMax)
		}
	}

	if len(pts) == 1 {
		positions = nil
		pts = []float64{pts[0], pts[0]}
	}

	var lineBuf strings.Builder
	stepX := width / float64(len(pts)-1)
	var lastX, lastY float64

	for i, v := range pts {
		x := float64(i) * stepX
		if positions != nil {
			x = positions[i] * width
		}
		y := valToY(v)
		if i == 0 {
			fmt.Fprintf(&lineBuf, "M%.1f,%.1f", x, y)
		} else {
			fmt.Fprintf(&lineBuf, " L%.1f,%.1f", x, y)
		}
		lastX, lastY = x, y
	}

	linePath := lineBuf.String()
	areaPath := fmt.Sprintf("%s L%.1f,%.1f L0.0,%.1f Z", linePath, lastX, height, height)

	sp.LinePath = linePath
	sp.AreaPath = areaPath
	sp.LastX = lastX
	sp.LastY = lastY
	sp.HasData = true
	return sp
}

// ============================================================================
// 1. lab-gpu widget (nvitop style)
// ============================================================================

type labGPUOverview struct {
	GPUCount        int
	AvgUtil         int
	MaxUtil         int
	TotalMemUsedGB  float64
	TotalMemTotalGB float64
	TotalMemPct     float64
	TotalPowerW     float64
	MaxTempC        int
	AnyVRAMAlert    bool
	AnyTempAlert    bool
	StatusText      string
	StatusLevel     string // "ok", "warn", "alert"
}

type labGPUCard struct {
	Index           int
	Name            string
	ShortName       string
	UUID            string
	PState          string
	UtilGPU         int
	UtilMem         int
	MemUsedGB       float64
	MemTotalGB      float64
	MemUsedMiB      int
	MemTotalMiB     int
	MemPct          float64
	VRAMThresholdGB float64
	VRAMTickPct     float64
	VRAMAlert       bool
	VRAMWarn        bool
	PowerDraw       float64
	PowerLimit      float64
	PowerHasLimit   bool
	PowerPct        float64
	TempC           int
	TempPct         float64
	TempThresholdC  int
	TempTickPct     float64
	TempAlert       bool
	TempWarn        bool
	HasFan          bool
	FanPct          int
	ClockSM         int
	ClockMem        int
	MaxSMClock      int
	ClockSMPct      float64
	HistorySpan     string
	SparkUtil       labSparkline
	SparkMem        labSparkline
	SparkPower      labSparkline
	SparkTemp       labSparkline
	HistUtil        []labTimedSample
	HistMem         []labTimedSample
	HistPower       []labTimedSample
	HistTemp        []labTimedSample
	HistClock       []labTimedSample
	MetricItems     []labMetricItem
}

type labGPUWidget struct {
	widgetBase        `yaml:",inline"`
	Key               string            `yaml:"id"`
	URL               string            `yaml:"url"`
	Display           string            `yaml:"display"`
	Metrics           map[string]string `yaml:"metrics"`
	Show              []string          `yaml:"show"`
	History           string            `yaml:"history"`
	VRAMThresholdGB   float64           `yaml:"vram-threshold-gb"`
	TempThresholdC    int               `yaml:"temp-threshold-c"`
	DefaultPowerLimit float64           `yaml:"default-power-limit"`
	MaxSMClock        int               `yaml:"max-sm-clock"`
	Available         bool              `yaml:"-"`
	Stale             bool              `yaml:"-"`
	UpdatedAt         int64             `yaml:"-"`
	Overview          labGPUOverview    `yaml:"-"`
	GPUs              []labGPUCard      `yaml:"-"`
	clockRings        map[int]*labMetricRing
	lastCurveAt       time.Time
}

func (w *labGPUWidget) defaultLabKey() string { return "gpu" }
func (w *labGPUWidget) getLabKey() string     { return w.Key }
func (w *labGPUWidget) setLabKey(k string)    { w.Key = k }

func shortenGPUName(name string) string {
	s := strings.TrimSpace(name)
	s = strings.TrimPrefix(s, "NVIDIA ")
	s = strings.TrimPrefix(s, "GeForce ")
	s = strings.TrimSuffix(s, " GPU")
	return strings.TrimSpace(s)
}

func (w *labGPUWidget) initialize() error {
	w.withTitle("GPU 监控").withCacheDuration(1 * time.Second)
	if w.URL == "" {
		w.URL = "http://127.0.0.1:8002/api/gpu"
	}
	// vram-threshold-gb: 0 (default) means 95% of each card's total memory.
	if w.TempThresholdC <= 0 {
		w.TempThresholdC = 80
	}
	if w.DefaultPowerLimit <= 0 {
		w.DefaultPowerLimit = 140.0
	}
	if w.MaxSMClock <= 0 {
		w.MaxSMClock = 2600
	}
	return nil
}

func (w *labGPUWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	res, _, err := fetchLabCollectorJSON(ctx, w.URL, 3*time.Second)
	if err != nil || !res.Get("available").Bool() {
		w.Available = false
		return
	}

	w.Available = true
	w.Stale = res.Get("stale").Bool()
	w.UpdatedAt = res.Get("updated_at").Int()

	gpuArr := res.Get("gpus").Array()
	cards := make([]labGPUCard, 0, len(gpuArr))

	var (
		sumUtil         int
		maxUtil         int
		totalMemUsedGB  float64
		totalMemTotalGB float64
		totalPowerW     float64
		maxTempC        int
		anyVRAMAlert    bool
		anyVRAMWarn     bool
		anyTempAlert    bool
		anyTempWarn     bool
	)

	const giB = 1073741824.0
	const miB = 1048576.0

	refreshCurves := w.lastCurveAt.IsZero() || time.Since(w.lastCurveAt) >= labCurveCacheInterval || len(w.GPUs) != len(gpuArr)
	if refreshCurves {
		w.lastCurveAt = time.Now()
	}

	for gpuPos, g := range gpuArr {
		name := g.Get("name").String()
		utilGPU := int(g.Get("utilization.gpu").Int())
		utilMem := int(g.Get("utilization.memory").Int())
		memUsedBytes := g.Get("memory.used").Float()
		memTotalBytes := g.Get("memory.total").Float()
		if memTotalBytes <= 0 {
			memTotalBytes = 8 * giB
		}

		memUsedGB := memUsedBytes / giB
		memTotalGB := memTotalBytes / giB
		memUsedMiB := int(math.Round(memUsedBytes / miB))
		memTotalMiB := int(math.Round(memTotalBytes / miB))
		memPct := clampPct((memUsedBytes / memTotalBytes) * 100.0)

		vramThr := w.VRAMThresholdGB
		if vramThr <= 0 {
			vramThr = memTotalGB * 0.95
		}
		vramTickPct := clampPct((vramThr / memTotalGB) * 100.0)
		vramAlert := memUsedGB > vramThr
		vramWarn := !vramAlert && memUsedGB > (vramThr-0.8)

		powerDraw := g.Get("power.draw").Float()
		powerLimit := w.DefaultPowerLimit
		powerHasLimit := false
		if limRes := g.Get("power.limit"); limRes.Exists() && limRes.Type != gjson.Null && limRes.Float() > 0 {
			powerLimit = limRes.Float()
			powerHasLimit = true
		}
		powerPct := clampPct((powerDraw / powerLimit) * 100.0)

		tempC := int(g.Get("temperature").Int())
		tempPct := clampPct(float64(tempC))
		tempTickPct := clampPct(float64(w.TempThresholdC))
		tempAlert := tempC >= w.TempThresholdC
		tempWarn := !tempAlert && tempC >= (w.TempThresholdC-8)

		hasFan := false
		fanPct := 0
		if fanRes := g.Get("fan"); fanRes.Exists() && fanRes.Type != gjson.Null {
			hasFan = true
			fanPct = int(fanRes.Int())
		}

		clockSM := int(g.Get("clocks.sm").Int())
		clockMem := int(g.Get("clocks.mem").Int())
		clockSMPct := clampPct((float64(clockSM) / float64(w.MaxSMClock)) * 100.0)

		gpuIdx := int(g.Get("index").Int())
		if w.clockRings == nil {
			w.clockRings = make(map[int]*labMetricRing)
		}
		ring := w.clockRings[gpuIdx]
		if ring == nil {
			ring = &labMetricRing{}
			w.clockRings[gpuIdx] = ring
		}
		sampleTS := w.UpdatedAt
		if sampleTS <= 0 {
			sampleTS = time.Now().Unix()
		}
		ring.Push(sampleTS, float64(clockSM))

		var histUtil, histMem, histPower, histTemp, histClock []labTimedSample
		var sparkUtil, sparkMem, sparkPower, sparkTemp labSparkline
		var histSpan string

		if !refreshCurves && gpuPos < len(w.GPUs) && len(w.GPUs[gpuPos].HistUtil) > 0 {
			prev := &w.GPUs[gpuPos]
			histUtil = prev.HistUtil
			histMem = prev.HistMem
			histPower = prev.HistPower
			histTemp = prev.HistTemp
			histClock = prev.HistClock
			histSpan = prev.HistorySpan
			sparkUtil = prev.SparkUtil
			sparkMem = prev.SparkMem
			sparkPower = prev.SparkPower
			sparkTemp = prev.SparkTemp
		} else {
			// Parse history only on low-frequency curve refresh ticks (every 6s)
			histArr := g.Get("history").Array()
			histUtil = make([]labTimedSample, 0, len(histArr))
			histMem = make([]labTimedSample, 0, len(histArr))
			histPower = make([]labTimedSample, 0, len(histArr))
			histTemp = make([]labTimedSample, 0, len(histArr))

			for _, h := range histArr {
				t := h.Get("time").Int()
				u := h.Get("util").Float()
				mGB := h.Get("mem_used").Float() / giB
				p := h.Get("power").Float()
				tc := h.Get("temp").Float()

				histUtil = append(histUtil, labTimedSample{Time: t, Value: u})
				histMem = append(histMem, labTimedSample{Time: t, Value: mGB})
				histPower = append(histPower, labTimedSample{Time: t, Value: p})
				histTemp = append(histTemp, labTimedSample{Time: t, Value: tc})
			}
			histClock = ring.Snapshot()

			uVals, _, uPeak, span := sliceLabSamples(histUtil, 60*time.Minute)
			mVals, _, mPeak, _ := sliceLabSamples(histMem, 60*time.Minute)
			pVals, _, pPeak, _ := sliceLabSamples(histPower, 60*time.Minute)
			tVals, _, tPeak, _ := sliceLabSamples(histTemp, 60*time.Minute)
			histSpan = span
			sparkUtil = buildLabSparkline("占用", fmt.Sprintf("%d%%", utilGPU), fmt.Sprintf("峰值 %.0f%%", uPeak), "0–100%", uVals, 0, 100, 0, "", false)
			sparkUtil.Icon = "activity"
			sparkMem = buildLabSparkline("显存", fmt.Sprintf("%.2f GB", memUsedGB), fmt.Sprintf("峰值 %.1fG", mPeak), fmt.Sprintf("0–%.0f GB", memTotalGB), mVals, 0, memTotalGB, w.VRAMThresholdGB, fmt.Sprintf("%.1fG", w.VRAMThresholdGB), vramAlert || mPeak > w.VRAMThresholdGB)
			sparkMem.Icon = "memory-stick"
			sparkPower = buildLabSparkline("功率", fmt.Sprintf("%.1f W", powerDraw), fmt.Sprintf("峰值 %.0fW", pPeak), fmt.Sprintf("0–%.0f W", powerLimit), pVals, 0, powerLimit, 0, "", false)
			sparkPower.Icon = "zap"
			sparkTemp = buildLabSparkline("温度", fmt.Sprintf("%d°C", tempC), fmt.Sprintf("峰值 %.0f°", tPeak), "0–100°C", tVals, 0, 100, float64(w.TempThresholdC), fmt.Sprintf("%d°C", w.TempThresholdC), tempAlert || int(tPeak) >= w.TempThresholdC)
			sparkTemp.Icon = "thermometer"
		}

		card := labGPUCard{
			Index:           gpuIdx,
			Name:            name,
			ShortName:       shortenGPUName(name),
			UUID:            g.Get("uuid").String(),
			PState:          g.Get("pstate").String(),
			UtilGPU:         utilGPU,
			UtilMem:         utilMem,
			MemUsedGB:       memUsedGB,
			MemTotalGB:      memTotalGB,
			MemUsedMiB:      memUsedMiB,
			MemTotalMiB:     memTotalMiB,
			MemPct:          memPct,
			VRAMThresholdGB: vramThr,
			VRAMTickPct:     vramTickPct,
			VRAMAlert:       vramAlert,
			VRAMWarn:        vramWarn,
			PowerDraw:       powerDraw,
			PowerLimit:      powerLimit,
			PowerHasLimit:   powerHasLimit,
			PowerPct:        powerPct,
			TempC:           tempC,
			TempPct:         tempPct,
			TempThresholdC:  w.TempThresholdC,
			TempTickPct:     tempTickPct,
			TempAlert:       tempAlert,
			TempWarn:        tempWarn,
			HasFan:          hasFan,
			FanPct:          fanPct,
			ClockSM:         clockSM,
			ClockMem:        clockMem,
			MaxSMClock:      w.MaxSMClock,
			ClockSMPct:      clockSMPct,
			HistorySpan:     histSpan,
			SparkUtil:       sparkUtil,
			SparkMem:        sparkMem,
			SparkPower:      sparkPower,
			SparkTemp:       sparkTemp,
			HistUtil:        histUtil,
			HistMem:         histMem,
			HistPower:       histPower,
			HistTemp:        histTemp,
			HistClock:       histClock,
		}
		cards = append(cards, card)

		sumUtil += utilGPU
		if utilGPU > maxUtil {
			maxUtil = utilGPU
		}
		totalMemUsedGB += memUsedGB
		totalMemTotalGB += memTotalGB
		totalPowerW += powerDraw
		if tempC > maxTempC {
			maxTempC = tempC
		}
		if vramAlert {
			anyVRAMAlert = true
		}
		if vramWarn {
			anyVRAMWarn = true
		}
		if tempAlert {
			anyTempAlert = true
		}
		if tempWarn {
			anyTempWarn = true
		}
	}

	avgUtil := 0
	if len(cards) > 0 {
		avgUtil = sumUtil / len(cards)
	}
	totalMemPct := 0.0
	if totalMemTotalGB > 0 {
		totalMemPct = clampPct((totalMemUsedGB / totalMemTotalGB) * 100.0)
	}

	statusText := "正常"
	statusLevel := "ok"
	if anyVRAMAlert {
		statusText = "显存超限"
		if w.VRAMThresholdGB > 0 {
			statusText = fmt.Sprintf("显存超限 (>%.1f GB)", w.VRAMThresholdGB)
		}
		statusLevel = "alert"
	} else if anyTempAlert {
		statusText = fmt.Sprintf("高温告警 (≥%d°C)", w.TempThresholdC)
		statusLevel = "alert"
	} else if anyVRAMWarn {
		statusText = "显存接近上限"
		statusLevel = "warn"
	} else if anyTempWarn {
		statusText = "温度偏高"
		statusLevel = "warn"
	}

	w.GPUs = cards
	w.Overview = labGPUOverview{
		GPUCount:        len(cards),
		AvgUtil:         avgUtil,
		MaxUtil:         maxUtil,
		TotalMemUsedGB:  totalMemUsedGB,
		TotalMemTotalGB: totalMemTotalGB,
		TotalMemPct:     totalMemPct,
		TotalPowerW:     totalPowerW,
		MaxTempC:        maxTempC,
		AnyVRAMAlert:    anyVRAMAlert,
		AnyTempAlert:    anyTempAlert,
		StatusText:      statusText,
		StatusLevel:     statusLevel,
	}
}

type labGPUViewModel struct {
	labViewHeader
	Available       bool
	Stale           bool
	VRAMThresholdGB float64
	TempThresholdC  int
	Overview        labGPUOverview
	GPUs            []labGPUCard
	DisplayMode     string
	HistoryWindow   string
	UseCustomFlow   bool
}

func buildGPUMetricItem(card *labGPUCard, metricKey, mode string, win time.Duration) labMetricItem {
	switch metricKey {
	case "util":
		vals, _, peak, span := sliceLabSamples(card.HistUtil, win)
		sp := buildLabSparkline("占用", fmt.Sprintf("%d%%", card.UtilGPU), fmt.Sprintf("峰值 %.0f%%", peak), "0–100%", vals, 0, 100, 0, "", false)
		sp.Icon = "activity"
		return labMetricItem{
			Key:          "util",
			Label:        "占用",
			ShortLabel:   "占用",
			Icon:         "activity",
			Mode:         mode,
			ValueText:    fmt.Sprintf("%d", card.UtilGPU),
			UnitText:     "%",
			BarValueText: fmt.Sprintf("%d%%", card.UtilGPU),
			SubText:      fmt.Sprintf("显存控 %d%%", card.UtilMem),
			Pct:          float64(card.UtilGPU),
			FillLevel:    "neutral",
			Spark:        sp,
			Gauge:        buildLabGauge(float64(card.UtilGPU), "accent", false, 0, ""),
			HistorySpan:  span,
		}

	case "vram":
		fill := "accent"
		if card.VRAMAlert {
			fill = "alert"
		} else if card.VRAMWarn {
			fill = "warn"
		}
		vals, _, peak, span := sliceLabSamples(card.HistMem, win)
		sp := buildLabSparkline(
			"显存",
			fmt.Sprintf("%.2f GB", card.MemUsedGB),
			fmt.Sprintf("峰值 %.1fG", peak),
			fmt.Sprintf("0–%.0f GB", card.MemTotalGB),
			vals, 0, card.MemTotalGB, card.VRAMThresholdGB, fmt.Sprintf("<%.1fG", card.VRAMThresholdGB),
			card.VRAMAlert || peak > card.VRAMThresholdGB,
		)
		sp.Icon = "memory-stick"
		tickTitle := fmt.Sprintf("显存上限 %.1f GB", card.VRAMThresholdGB)
		return labMetricItem{
			Key:          "vram",
			Label:        "显存",
			ShortLabel:   "显存",
			Icon:         "memory-stick",
			Mode:         mode,
			ValueText:    fmt.Sprintf("%.2f", card.MemUsedGB),
			UnitText:     " GB",
			BarValueText: fmt.Sprintf("%.1f / %.0fG (%.0f%%)", card.MemUsedGB, card.MemTotalGB, card.MemPct),
			SubText:      fmt.Sprintf("%.0f%% · 上限 %.1fG", card.MemPct, card.VRAMThresholdGB),
			Pct:          card.MemPct,
			FillLevel:    fill,
			HasTick:      true,
			TickPct:      card.VRAMTickPct,
			TickTitle:    tickTitle,
			Spark:        sp,
			Gauge:        buildLabGauge(card.MemPct, fill, true, card.VRAMTickPct, tickTitle),
			HistorySpan:  span,
			Tooltip:      tickTitle,
		}

	case "power":
		vals, _, peak, span := sliceLabSamples(card.HistPower, win)
		sp := buildLabSparkline("功耗", fmt.Sprintf("%.1f W", card.PowerDraw), fmt.Sprintf("峰值 %.0fW", peak), fmt.Sprintf("0–%.0f W", card.PowerLimit), vals, 0, card.PowerLimit, 0, "", false)
		sp.Icon = "zap"
		return labMetricItem{
			Key:          "power",
			Label:        "功耗",
			ShortLabel:   "功耗",
			Icon:         "zap",
			Mode:         mode,
			ValueText:    fmt.Sprintf("%.1f", card.PowerDraw),
			UnitText:     " W",
			BarValueText: fmt.Sprintf("%.1f / %.0f W", card.PowerDraw, card.PowerLimit),
			SubText:      fmt.Sprintf("上限 %.0f W", card.PowerLimit),
			Pct:          card.PowerPct,
			FillLevel:    "neutral",
			Spark:        sp,
			Gauge:        buildLabGauge(card.PowerPct, "accent", false, 0, ""),
			HistorySpan:  span,
		}

	case "temp":
		fill := "neutral"
		gaugeFill := "accent"
		if card.TempAlert {
			fill = "alert"
			gaugeFill = "alert"
		} else if card.TempWarn {
			fill = "warn"
			gaugeFill = "warn"
		}
		vals, _, peak, span := sliceLabSamples(card.HistTemp, win)
		sp := buildLabSparkline(
			"温度",
			fmt.Sprintf("%d°C", card.TempC),
			fmt.Sprintf("峰值 %.0f°", peak),
			"0–100°C",
			vals, 0, 100, float64(card.TempThresholdC), fmt.Sprintf("<%d°C", card.TempThresholdC),
			card.TempAlert || int(peak) >= card.TempThresholdC,
		)
		sp.Icon = "thermometer"
		tickTitle := fmt.Sprintf("温度上限 %d°C", card.TempThresholdC)
		return labMetricItem{
			Key:          "temp",
			Label:        "温度",
			ShortLabel:   "温度",
			Icon:         "thermometer",
			Mode:         mode,
			ValueText:    fmt.Sprintf("%d", card.TempC),
			UnitText:     "°C",
			BarValueText: fmt.Sprintf("%d°C", card.TempC),
			SubText:      fmt.Sprintf("上限 %d°C", card.TempThresholdC),
			Pct:          card.TempPct,
			FillLevel:    fill,
			HasTick:      true,
			TickPct:      card.TempTickPct,
			TickTitle:    tickTitle,
			Spark:        sp,
			Gauge:        buildLabGauge(card.TempPct, gaugeFill, true, card.TempTickPct, tickTitle),
			HistorySpan:  span,
			Tooltip:      tickTitle,
		}

	default: // clock
		vals, _, peak, span := sliceLabSamples(card.HistClock, win)
		if len(vals) == 0 && card.ClockSM > 0 {
			vals = []float64{float64(card.ClockSM)}
			peak = float64(card.ClockSM)
		}
		sp := buildLabSparkline("频率", fmt.Sprintf("%d MHz", card.ClockSM), fmt.Sprintf("峰值 %.0f MHz", peak), fmt.Sprintf("0–%d MHz", card.MaxSMClock), vals, 0, float64(card.MaxSMClock), 0, "", false)
		sp.Icon = "audio-waveform"
		return labMetricItem{
			Key:          "clock",
			Label:        "频率",
			ShortLabel:   "频率",
			Icon:         "audio-waveform",
			Mode:         mode,
			ValueText:    fmt.Sprintf("%d", card.ClockSM),
			UnitText:     " MHz",
			BarValueText: fmt.Sprintf("SM %d / 显存 %d MHz", card.ClockSM, card.ClockMem),
			SubText:      fmt.Sprintf("显存 %d MHz", card.ClockMem),
			Pct:          card.ClockSMPct,
			FillLevel:    "neutral",
			Spark:        sp,
			Gauge:        buildLabGauge(card.ClockSMPct, "accent", false, 0, ""),
			HistorySpan:  span,
		}
	}
}

func buildGPUSummary(available bool, overview labGPUOverview, cards []labGPUCard) template.HTML {
	if !available {
		return template.HTML(labSummarySpan("lab-text-alert", "暂不可用"))
	}
	if len(cards) == 1 {
		c := cards[0]
		vCls := ""
		if c.VRAMAlert {
			vCls = "lab-text-alert"
		} else if c.VRAMWarn {
			vCls = "lab-text-warn"
		}
		out := fmt.Sprintf("占用 %d%% · 显存 %s", c.UtilGPU, labSummarySpan(vCls, fmt.Sprintf("%.1f/%.0fG", c.MemUsedGB, c.MemTotalGB)))
		if c.TempAlert {
			out += " · " + labSummarySpan("lab-text-alert", fmt.Sprintf("%d°C", c.TempC))
		}
		return template.HTML(out)
	}
	if len(cards) > 1 {
		vCls := ""
		if overview.AnyVRAMAlert {
			vCls = "lab-text-alert"
		}
		return template.HTML(fmt.Sprintf("占用 %d%% · 显存 %s", overview.AvgUtil, labSummarySpan(vCls, fmt.Sprintf("%.1f/%.0fG", overview.TotalMemUsedGB, overview.TotalMemTotalGB))))
	}
	return ""
}

func (w *labGPUWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	key := w.Key
	if key == "" {
		key = w.defaultLabKey()
	}
	spec := labWidgetViewSpec{
		WidgetID:        w.GetID(),
		WidgetKey:       key,
		Title:           w.Title,
		AllowedModes:    []string{"default", "bar", "graph", "gauge", "text"},
		DefaultMode:     "default",
		YAMLDisplay:     w.Display,
		YAMLHistory:     w.History,
		YAMLMetrics:     w.Metrics,
		YAMLShow:        w.Show,
		SupportsHistory: true,
		MetricSpecs: []labMetricSpec{
			{Key: "util", Label: "占用", Icon: "activity", AllowedModes: []string{"bar", "graph", "gauge", "text"}},
			{Key: "vram", Label: "显存", Icon: "memory-stick", AllowedModes: []string{"bar", "graph", "gauge", "text"}},
			{Key: "power", Label: "功耗", Icon: "zap", AllowedModes: []string{"bar", "graph", "gauge", "text"}},
			{Key: "temp", Label: "温度", Icon: "thermometer", AllowedModes: []string{"bar", "graph", "gauge", "text"}},
			{Key: "clock", Label: "频率", Icon: "audio-waveform", AllowedModes: []string{"bar", "graph", "gauge", "text"}},
		},
	}
	resolved := resolveLabWidgetView(spec, prefs)

	cards := make([]labGPUCard, len(w.GPUs))
	for i := range w.GPUs {
		c := w.GPUs[i]
		// Reuse pre-built 1h sparklines when available; otherwise slice for custom history window
		if resolved.HistoryDur != 60*time.Minute || !c.SparkUtil.HasData {
			uVals, _, uPeak, span := sliceLabSamples(c.HistUtil, resolved.HistoryDur)
			mVals, _, mPeak, _ := sliceLabSamples(c.HistMem, resolved.HistoryDur)
			pVals, _, pPeak, _ := sliceLabSamples(c.HistPower, resolved.HistoryDur)
			tVals, _, tPeak, _ := sliceLabSamples(c.HistTemp, resolved.HistoryDur)

			c.HistorySpan = span
			c.SparkUtil = buildLabSparkline("占用", fmt.Sprintf("%d%%", c.UtilGPU), fmt.Sprintf("峰值 %.0f%%", uPeak), "0–100%", uVals, 0, 100, 0, "", false)
			c.SparkUtil.Icon = "activity"
			c.SparkMem = buildLabSparkline("显存", fmt.Sprintf("%.2f GB", c.MemUsedGB), fmt.Sprintf("峰值 %.1fG", mPeak), fmt.Sprintf("0–%.0f GB", c.MemTotalGB), mVals, 0, c.MemTotalGB, c.VRAMThresholdGB, fmt.Sprintf("%.1fG", c.VRAMThresholdGB), c.VRAMAlert || mPeak > c.VRAMThresholdGB)
			c.SparkMem.Icon = "memory-stick"
			c.SparkPower = buildLabSparkline("功率", fmt.Sprintf("%.1f W", c.PowerDraw), fmt.Sprintf("峰值 %.0fW", pPeak), fmt.Sprintf("0–%.0f W", c.PowerLimit), pVals, 0, c.PowerLimit, 0, "", false)
			c.SparkPower.Icon = "zap"
			c.SparkTemp = buildLabSparkline("温度", fmt.Sprintf("%d°C", c.TempC), fmt.Sprintf("峰值 %.0f°", tPeak), "0–100°C", tVals, 0, 100, float64(c.TempThresholdC), fmt.Sprintf("%d°C", c.TempThresholdC), c.TempAlert || int(tPeak) >= c.TempThresholdC)
			c.SparkTemp.Icon = "thermometer"
		}

		if resolved.UseCustomFlow {
			items := make([]labMetricItem, 0, len(resolved.Show))
			for idx, mk := range resolved.Show {
				item := buildGPUMetricItem(&c, mk, resolved.MetricModes[mk], resolved.HistoryDur)
				item.PartID = fmt.Sprintf("g%d-%d-%s", c.Index, idx, mk)
				items = append(items, item)
			}
			c.MetricItems = layoutLabMetricFlow(items)
		}
		cards[i] = c
	}

	vm := labGPUViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(labWidgetDefaultIcon(w.Type), "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildGPUSummary(w.Available, w.Overview, cards),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		Available:       w.Available,
		Stale:           w.Stale,
		VRAMThresholdGB: w.VRAMThresholdGB,
		TempThresholdC:  w.TempThresholdC,
		Overview:        w.Overview,
		GPUs:            cards,
		DisplayMode:     resolved.Display,
		HistoryWindow:   resolved.History,
		UseCustomFlow:   resolved.UseCustomFlow,
	}
	return executeTemplateIsolated(labGPUTemplate, vm)
}

func (w *labGPUWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}

// ============================================================================
// 2. lab-system widget (CPU, Memory, Disks, Core Bars, Curves)
// ============================================================================

type labCoreBar struct {
	Index     int
	Name      string
	Usage     float64
	Pct       float64
	Busy      bool
	HeatLevel int
}

type labDiskInfo struct {
	Path        string
	Label       string
	Filesystem  string
	TotalGB     float64
	UsedGB      float64
	FreeGB      float64
	UsedPct     float64
	IsCDrive    bool
	WarnFreeGB  float64
	WarnTickPct float64
	HasTick     bool
	Alert       bool
}

type labSystemWidget struct {
	widgetBase     `yaml:",inline"`
	Key            string            `yaml:"id"`
	URL            string            `yaml:"url"`
	Display        string            `yaml:"display"`
	Metrics        map[string]string `yaml:"metrics"`
	Show           []string          `yaml:"show"`
	History        string            `yaml:"history"`
	Paths          []string          `yaml:"paths"`
	CDriveWarnGB   float64           `yaml:"c-drive-warn-gb"`
	MemWarnPct     float64           `yaml:"mem-warn-pct"`
	CPUWarnPct     float64           `yaml:"cpu-warn-pct"`
	LoadWarn       float64           `yaml:"load-warn"`
	Available      bool              `yaml:"-"`
	Stale          bool              `yaml:"-"`
	UpdatedAt      int64             `yaml:"-"`
	CPUUsage       float64           `yaml:"-"`
	CPUUsagePct    float64           `yaml:"-"`
	Cores          []labCoreBar      `yaml:"-"`
	CoreCount      int               `yaml:"-"`
	MaxCoreIndex   int               `yaml:"-"`
	MaxCoreUsage   float64           `yaml:"-"`
	Load1          float64           `yaml:"-"`
	Load5          float64           `yaml:"-"`
	Load15         float64           `yaml:"-"`
	MemUsedGB      float64           `yaml:"-"`
	MemTotalGB     float64           `yaml:"-"`
	MemAvailGB     float64           `yaml:"-"`
	MemUsedPct     float64           `yaml:"-"`
	MemAlert       bool              `yaml:"-"`
	MemLockWarn    bool              `yaml:"-"` // >6 GB needs ram.lock per AGENTS.md
	SwapTotalGB    float64           `yaml:"-"`
	SwapUsedGB     float64           `yaml:"-"`
	UptimeText     string            `yaml:"-"`
	TempAvailable  bool              `yaml:"-"`
	TempSummary    string            `yaml:"-"`
	Disks          []labDiskInfo     `yaml:"-"`
	HistCPU        []labTimedSample  `yaml:"-"`
	HistMem        []labTimedSample  `yaml:"-"`
	loadRing       labMetricRing
	coreMaxRing    labMetricRing
	diskRings      map[string]*labMetricRing
	lastCurveAt    time.Time
	cachedSpan     string
	cachedSparkCPU labSparkline
	cachedSparkMem labSparkline
}

func (w *labSystemWidget) defaultLabKey() string { return strings.TrimPrefix(w.Type, "lab-") }
func (w *labSystemWidget) getLabKey() string     { return w.Key }
func (w *labSystemWidget) setLabKey(k string)    { w.Key = k }

func (w *labSystemWidget) initialize() error {
	title := "系统监控"
	switch w.Type {
	case "lab-cpu":
		title = "CPU 监控"
	case "lab-memory":
		title = "内存"
	case "lab-disks":
		title = "磁盘"
	}
	w.withTitle(title).withCacheDuration(1 * time.Second)
	if w.URL == "" {
		w.URL = "http://127.0.0.1:8002/api/system"
	}
	if w.CDriveWarnGB <= 0 {
		w.CDriveWarnGB = 30.0
	}
	if w.MemWarnPct <= 0 {
		w.MemWarnPct = 85.0
	}
	if w.CPUWarnPct <= 0 {
		w.CPUWarnPct = 85.0
	}
	return nil
}

func (w *labSystemWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	res, _, err := fetchLabCollectorJSON(ctx, w.URL, 3*time.Second)
	if err != nil || !res.Get("available").Bool() {
		w.Available = false
		return
	}

	const giB = 1073741824.0

	w.Available = true
	w.Stale = res.Get("stale").Bool()
	w.CPUUsage = res.Get("cpu.usage_percent").Float()
	w.CPUUsagePct = clampPct(w.CPUUsage)

	// Parse & numerically sort cores (cpu0..cpu19)
	coresMap := res.Get("cpu.cores").Map()
	cores := make([]labCoreBar, 0, len(coresMap))
	for name, val := range coresMap {
		idx := 0
		if m := coreIndexPattern.FindStringSubmatch(name); len(m) > 1 {
			idx, _ = strconv.Atoi(m[1])
		}
		u := val.Float()
		cores = append(cores, labCoreBar{
			Index:     idx,
			Name:      name,
			Usage:     u,
			Pct:       clampPct(u),
			Busy:      u >= 50.0,
			HeatLevel: labCoreHeatLevel(u),
		})
	}
	sort.Slice(cores, func(i, j int) bool {
		return cores[i].Index < cores[j].Index
	})

	maxCoreIdx := 0
	maxCoreVal := 0.0
	for _, c := range cores {
		if c.Usage > maxCoreVal {
			maxCoreVal = c.Usage
			maxCoreIdx = c.Index
		}
	}
	w.Cores = cores
	w.CoreCount = len(cores)
	w.MaxCoreIndex = maxCoreIdx
	w.MaxCoreUsage = maxCoreVal

	loadArr := res.Get("load").Array()
	if len(loadArr) > 0 {
		w.Load1 = loadArr[0].Float()
	}
	if len(loadArr) > 1 {
		w.Load5 = loadArr[1].Float()
	}
	if len(loadArr) > 2 {
		w.Load15 = loadArr[2].Float()
	}

	memTotal := res.Get("memory.total").Float()
	memUsed := res.Get("memory.used").Float()
	memAvail := res.Get("memory.available").Float()
	w.MemTotalGB = memTotal / giB
	w.MemUsedGB = memUsed / giB
	w.MemAvailGB = memAvail / giB
	w.MemUsedPct = clampPct(res.Get("memory.used_percent").Float())
	w.MemAlert = w.MemUsedPct >= w.MemWarnPct
	w.MemLockWarn = w.MemUsedGB >= 6.0
	w.SwapTotalGB = res.Get("memory.swap_total").Float() / giB
	w.SwapUsedGB = res.Get("memory.swap_used").Float() / giB

	w.UptimeText = formatDurationCN(int64(res.Get("uptime").Float()))

	// Temperatures
	if res.Get("temperatures.available").Bool() {
		sensors := res.Get("temperatures.sensors").Array()
		parts := make([]string, 0, len(sensors))
		for _, s := range sensors {
			parts = append(parts, fmt.Sprintf("%s %.0f°C", s.Get("label").String(), s.Get("celsius").Float()))
		}
		if len(parts) > 0 {
			w.TempAvailable = true
			w.TempSummary = strings.Join(parts, " · ")
		} else {
			w.TempAvailable = false
			w.TempSummary = "未读到温度传感器"
		}
	} else {
		w.TempAvailable = false
		w.TempSummary = "未读到温度传感器"
	}

	// Disks: put C drive first so mobile first screen always highlights C drive right below Memory
	diskArr := res.Get("disks").Array()
	disks := make([]labDiskInfo, 0, len(diskArr))
	for _, d := range diskArr {
		path := d.Get("path").String()
		totalB := d.Get("total").Float()
		freeB := d.Get("available_bytes").Float()
		usedB := totalB - freeB
		if totalB <= 0 || d.Get("available").Type == gjson.False ||
			(len(w.Paths) > 0 && !slices.Contains(w.Paths, path)) {
			continue
		}
		totalGB := totalB / giB
		freeGB := freeB / giB
		usedGB := usedB / giB
		usedPct := clampPct((usedB / totalB) * 100.0)
		isC := strings.EqualFold(path, "/mnt/c")

		label := "系统盘"
		if isC {
			label = "C 盘 (/mnt/c)"
		} else if path == "/usr" || path == "/" {
			label = fmt.Sprintf("系统盘 (%s)", path)
		} else if path != "" {
			label = path
		}

		hasTick := false
		tickPct := 0.0
		alert := false
		if isC {
			hasTick = totalGB > w.CDriveWarnGB
			tickPct = clampPct(((totalGB - w.CDriveWarnGB) / totalGB) * 100.0)
			alert = freeGB < w.CDriveWarnGB
		} else {
			alert = usedPct >= 90.0
		}

		disks = append(disks, labDiskInfo{
			Path:        path,
			Label:       label,
			Filesystem:  d.Get("filesystem").String(),
			TotalGB:     totalGB,
			UsedGB:      usedGB,
			FreeGB:      freeGB,
			UsedPct:     usedPct,
			IsCDrive:    isC,
			WarnFreeGB:  w.CDriveWarnGB,
			WarnTickPct: tickPct,
			HasTick:     hasTick,
			Alert:       alert,
		})
	}
	sort.SliceStable(disks, func(i, j int) bool {
		if disks[i].IsCDrive != disks[j].IsCDrive {
			return disks[i].IsCDrive
		}
		return disks[i].Path < disks[j].Path
	})
	w.Disks = disks

	// History curves (skip null values for cpu; retain timestamps for per-request window slicing)
	sampleTS := res.Get("updated_at").Int()
	if sampleTS <= 0 {
		sampleTS = time.Now().Unix()
	}
	w.UpdatedAt = sampleTS
	w.loadRing.Push(sampleTS, w.Load1)
	if len(w.Cores) > 0 {
		w.coreMaxRing.Push(sampleTS, w.MaxCoreUsage)
	}
	if w.diskRings == nil {
		w.diskRings = make(map[string]*labMetricRing)
	}
	for _, d := range w.Disks {
		r := w.diskRings[d.Path]
		if r == nil {
			r = &labMetricRing{}
			w.diskRings[d.Path] = r
		}
		r.Push(sampleTS, d.UsedPct)
	}

	refreshCurves := w.lastCurveAt.IsZero() || time.Since(w.lastCurveAt) >= labCurveCacheInterval || len(w.HistCPU) == 0
	if refreshCurves {
		w.lastCurveAt = time.Now()
		histArr := res.Get("history").Array()
		histCPU := make([]labTimedSample, 0, len(histArr))
		histMem := make([]labTimedSample, 0, len(histArr))

		for _, h := range histArr {
			t := h.Get("time").Int()
			cpuRes := h.Get("cpu")
			if cpuRes.Exists() && cpuRes.Type != gjson.Null {
				histCPU = append(histCPU, labTimedSample{Time: t, Value: cpuRes.Float()})
			}
			mpRes := h.Get("mem_percent")
			if mpRes.Exists() && mpRes.Type != gjson.Null {
				histMem = append(histMem, labTimedSample{Time: t, Value: mpRes.Float()})
			}
		}
		w.HistCPU = histCPU
		w.HistMem = histMem

		cVals, _, cPeak, span := sliceLabSamples(histCPU, 60*time.Minute)
		mVals, _, mPeak, _ := sliceLabSamples(histMem, 60*time.Minute)
		w.cachedSpan = span
		spCPU := buildLabSparkline("CPU", fmt.Sprintf("%.1f%%", w.CPUUsage), fmt.Sprintf("峰值 %.0f%%", cPeak), "0–100%", cVals, 0, 100, 0, "", false)
		spCPU.Icon = "cpu"
		spMem := buildLabSparkline("内存", fmt.Sprintf("%.1f GB", w.MemUsedGB), fmt.Sprintf("峰值 %.0f%%", mPeak), fmt.Sprintf("0–%.0f GB", w.MemTotalGB), mVals, 0, 100, w.MemWarnPct, fmt.Sprintf("%.0f%%", w.MemWarnPct), w.MemAlert)
		spMem.Icon = "memory-stick"
		w.cachedSparkCPU = spCPU
		w.cachedSparkMem = spMem
	}
}

type labSystemViewModel struct {
	labViewHeader
	Section       string
	ShowCPUInfo   bool
	Available     bool
	Stale         bool
	CPUUsage      float64
	CPUUsagePct   float64
	Cores         []labCoreBar
	CoreCount     int
	MaxCoreIndex  int
	MaxCoreUsage  float64
	Load1         float64
	Load5         float64
	Load15        float64
	MemUsedGB     float64
	MemTotalGB    float64
	MemAvailGB    float64
	MemUsedPct    float64
	MemWarnPct    float64
	MemAlert      bool
	MemLockWarn   bool
	UptimeText    string
	TempAvailable bool
	TempSummary   string
	Disks         []labDiskInfo
	HistorySpan   string
	SparkCPU      labSparkline
	SparkMem      labSparkline
	DisplayMode   string
	HistoryWindow string
	UseCustomFlow bool
	MetricItems   []labMetricItem
}

func (w *labSystemWidget) buildSystemMetricItems(metricKey, mode string, win time.Duration) []labMetricItem {
	switch metricKey {
	case "memory":
		fill := "accent"
		if w.MemAlert {
			fill = "alert"
		} else if w.MemLockWarn {
			fill = "warn"
		}
		vals, _, peak, span := sliceLabSamples(w.HistMem, win)
		sp := buildLabSparkline("内存", fmt.Sprintf("%.1f GB", w.MemUsedGB), fmt.Sprintf("峰值 %.0f%%", peak), fmt.Sprintf("0–%.0f GB", w.MemTotalGB), vals, 0, 100, w.MemWarnPct, fmt.Sprintf("%.0f%%", w.MemWarnPct), w.MemAlert)
		sp.Icon = "memory-stick"
		tickTitle := fmt.Sprintf("内存警戒 %.0f%%", w.MemWarnPct)
		return []labMetricItem{{
			Key:          "memory",
			Label:        "内存",
			ShortLabel:   "内存",
			Icon:         "memory-stick",
			Mode:         mode,
			ValueText:    fmt.Sprintf("%.1f", w.MemUsedGB),
			UnitText:     " GB",
			BarValueText: fmt.Sprintf("%.1f / %.0fG (%.0f%%)", w.MemUsedGB, w.MemTotalGB, w.MemUsedPct),
			SubText:      fmt.Sprintf("%.0f%% · 剩 %.1fG", w.MemUsedPct, w.MemAvailGB),
			Pct:          w.MemUsedPct,
			FillLevel:    fill,
			HasTick:      true,
			TickPct:      w.MemWarnPct,
			TickTitle:    tickTitle,
			Spark:        sp,
			Gauge:        buildLabGauge(w.MemUsedPct, fill, true, w.MemWarnPct, tickTitle),
			HistorySpan:  span,
			Tooltip:      tickTitle,
		}}

	case "cpu":
		fill := "neutral"
		gaugeFill := "accent"
		if w.CPUUsage >= w.CPUWarnPct {
			fill = "alert"
			gaugeFill = "alert"
		} else if w.CPUUsage >= w.CPUWarnPct-15 {
			fill = "warn"
			gaugeFill = "warn"
		}
		vals, _, peak, span := sliceLabSamples(w.HistCPU, win)
		sp := buildLabSparkline("CPU", fmt.Sprintf("%.1f%%", w.CPUUsage), fmt.Sprintf("峰值 %.0f%%", peak), "0–100%", vals, 0, 100, w.CPUWarnPct, fmt.Sprintf("%.0f%%", w.CPUWarnPct), w.CPUUsage >= w.CPUWarnPct)
		sp.Icon = "cpu"
		return []labMetricItem{{
			Key:          "cpu",
			Label:        "CPU 总占用",
			ShortLabel:   "CPU",
			Icon:         "cpu",
			Mode:         mode,
			ValueText:    fmt.Sprintf("%.1f", w.CPUUsage),
			UnitText:     "%",
			BarValueText: fmt.Sprintf("%.1f%%", w.CPUUsage),
			SubText:      fmt.Sprintf("%d 核 · 最高 #%d %.0f%%", w.CoreCount, w.MaxCoreIndex, w.MaxCoreUsage),
			Pct:          w.CPUUsagePct,
			FillLevel:    fill,
			HasTick:      w.CPUWarnPct > 0 && w.CPUWarnPct < 100,
			TickPct:      w.CPUWarnPct,
			TickTitle:    fmt.Sprintf("CPU 警戒 %.0f%%", w.CPUWarnPct),
			Spark:        sp,
			Gauge:        buildLabGauge(w.CPUUsagePct, gaugeFill, true, w.CPUWarnPct, fmt.Sprintf("CPU 警戒 %.0f%%", w.CPUWarnPct)),
			HistorySpan:  span,
		}}

	case "cores":
		activeCores := 0
		for _, c := range w.Cores {
			if c.Usage >= 10.0 {
				activeCores++
			}
		}
		summary := fmt.Sprintf("最高 #%d %.0f%% · 活跃 %d/%d", w.MaxCoreIndex, w.MaxCoreUsage, activeCores, w.CoreCount)
		vals, _, peak, span := sliceLabSamples(w.coreMaxRing.samples, win)
		sp := buildLabSparkline("每核占用", fmt.Sprintf("#%d %.0f%%", w.MaxCoreIndex, w.MaxCoreUsage), fmt.Sprintf("峰值 %.0f%%", peak), "0–100%", vals, 0, 100, 0, "", false)
		sp.Icon = "grid-3x3"
		return []labMetricItem{{
			Key:         "cores",
			Label:       "每核占用",
			ShortLabel:  "每核",
			Icon:        "grid-3x3",
			Mode:        mode,
			ValueText:   fmt.Sprintf("%.0f", w.MaxCoreUsage),
			UnitText:    "%",
			SubText:     fmt.Sprintf("最高 cpu%d · 活跃 %d/%d 核", w.MaxCoreIndex, activeCores, w.CoreCount),
			Pct:         clampPct(w.MaxCoreUsage),
			FillLevel:   ternary(w.MaxCoreUsage >= 90, "warn", "accent"),
			Cores:       w.Cores,
			CoreSummary: summary,
			Spark:       sp,
			HistorySpan: span,
		}}

	case "load":
		maxLoad := w.LoadWarn
		if maxLoad <= 0 {
			if w.CoreCount > 0 {
				maxLoad = float64(w.CoreCount)
			} else {
				maxLoad = 16.0
			}
		}
		warnLoad := maxLoad * 0.75
		loadPct := clampPct((w.Load1 / maxLoad) * 100.0)
		fill := "neutral"
		gaugeFill := "accent"
		if w.Load1 >= maxLoad {
			fill = "alert"
			gaugeFill = "alert"
		} else if w.Load1 >= warnLoad {
			fill = "warn"
			gaugeFill = "warn"
		}
		vals, _, peak, span := sliceLabSamples(w.loadRing.Snapshot(), win)
		if len(vals) == 0 {
			vals = []float64{w.Load1}
			peak = w.Load1
		}
		scaleMax := math.Max(maxLoad, peak*1.2)
		if scaleMax < 4 {
			scaleMax = 4
		}
		sp := buildLabSparkline("负载", fmt.Sprintf("%.2f", w.Load1), fmt.Sprintf("峰值 %.2f", peak), fmt.Sprintf("0–%.0f", scaleMax), vals, 0, scaleMax, warnLoad, fmt.Sprintf("%.0f", warnLoad), w.Load1 >= maxLoad)
		sp.Icon = "gauge"
		return []labMetricItem{{
			Key:          "load",
			Label:        "系统负载",
			ShortLabel:   "负载",
			Icon:         "gauge",
			Mode:         mode,
			ValueText:    fmt.Sprintf("%.2f", w.Load1),
			UnitText:     "",
			BarValueText: fmt.Sprintf("%.2f / %.2f / %.2f", w.Load1, w.Load5, w.Load15),
			SubText:      fmt.Sprintf("5m %.2f · 15m %.2f", w.Load5, w.Load15),
			Pct:          loadPct,
			FillLevel:    fill,
			HasTick:      true,
			TickPct:      75,
			TickTitle:    fmt.Sprintf("负载警戒 %.1f", warnLoad),
			Spark:        sp,
			Gauge:        buildLabGauge(loadPct, gaugeFill, true, 75, fmt.Sprintf("负载警戒 %.1f", warnLoad)),
			HistorySpan:  span,
		}}

	default: // disk
		items := make([]labMetricItem, 0, len(w.Disks))
		for _, d := range w.Disks {
			shortLbl := d.Label
			if d.IsCDrive {
				shortLbl = "C 盘"
			} else if strings.HasPrefix(d.Label, "系统盘") {
				shortLbl = "系统盘"
			}
			fill := "neutral"
			gaugeFill := "accent"
			if d.Alert {
				fill = "alert"
				gaugeFill = "alert"
			} else if d.UsedPct >= 80 {
				fill = "warn"
				gaugeFill = "warn"
			}
			var dVals []float64
			var dPeak float64
			var dSpan string
			if r := w.diskRings[d.Path]; r != nil {
				dVals, _, dPeak, dSpan = sliceLabSamples(r.Snapshot(), win)
			}
			if len(dVals) == 0 {
				dVals = []float64{d.UsedPct}
				dPeak = d.UsedPct
				dSpan = "实时采样"
			}
			tickVal := 0.0
			tickLbl := ""
			tickTitle := ""
			if d.HasTick {
				tickVal = d.WarnTickPct
				tickLbl = fmt.Sprintf("剩>%.0fG", d.WarnFreeGB)
				tickTitle = fmt.Sprintf("剩余 %.0f GB 警戒线", d.WarnFreeGB)
			}
			sp := buildLabSparkline(shortLbl, fmt.Sprintf("%.0f%%", d.UsedPct), fmt.Sprintf("剩 %.0fG", d.FreeGB), fmt.Sprintf("总 %.0fG", d.TotalGB), dVals, 0, 100, tickVal, tickLbl, d.Alert)
			sp.Icon = "hard-drive"
			_ = dPeak
			barText := fmt.Sprintf("剩 %.0f / %.0fG", d.FreeGB, d.TotalGB)
			if d.Alert {
				barText += " 告警"
			}
			items = append(items, labMetricItem{
				Key:          "disk",
				Label:        shortLbl,
				ShortLabel:   shortLbl,
				Icon:         "hard-drive",
				Mode:         mode,
				ValueText:    fmt.Sprintf("%.0f", d.FreeGB),
				UnitText:     "G 剩",
				BarValueText: barText,
				SubText:      fmt.Sprintf("已用 %.0f%% / %.0fG", d.UsedPct, d.TotalGB),
				Pct:          d.UsedPct,
				FillLevel:    fill,
				HasTick:      d.HasTick,
				TickPct:      d.WarnTickPct,
				TickTitle:    tickTitle,
				Spark:        sp,
				Gauge:        buildLabGauge(d.UsedPct, gaugeFill, d.HasTick, d.WarnTickPct, tickTitle),
				HistorySpan:  dSpan,
				Tooltip:      fmt.Sprintf("%s · %s", d.Label, d.Filesystem),
			})
		}
		return items
	}
}

func buildSystemSummary(w *labSystemWidget) template.HTML {
	if !w.Available {
		return template.HTML(labSummarySpan("lab-text-alert", "暂不可用"))
	}
	memCls := ""
	if w.MemAlert {
		memCls = "lab-text-alert"
	} else if w.MemLockWarn {
		memCls = "lab-text-warn"
	}
	switch w.Type {
	case "lab-cpu":
		return template.HTML(fmt.Sprintf("CPU %.1f%% · 负载 %.2f", w.CPUUsage, w.Load1))
	case "lab-memory":
		return template.HTML(fmt.Sprintf("内存 %s", labSummarySpan(memCls, fmt.Sprintf("%.1f/%.0fG (%.0f%%)", w.MemUsedGB, w.MemTotalGB, w.MemUsedPct))))
	case "lab-disks":
		for _, d := range w.Disks {
			if d.IsCDrive {
				dCls := ""
				if d.Alert {
					dCls = "lab-text-alert"
				}
				return template.HTML("C 盘剩 " + labSummarySpan(dCls, fmt.Sprintf("%.0fG", d.FreeGB)))
			}
		}
		if len(w.Disks) > 0 {
			d := w.Disks[0]
			dCls := ""
			if d.Alert {
				dCls = "lab-text-alert"
			}
			return template.HTML("剩 " + labSummarySpan(dCls, fmt.Sprintf("%.0fG", d.FreeGB)))
		}
		return ""
	default:
		out := fmt.Sprintf("内存 %s · CPU %.1f%%", labSummarySpan(memCls, fmt.Sprintf("%.0f%%", w.MemUsedPct)), w.CPUUsage)
		for _, d := range w.Disks {
			if d.Alert {
				out += " · " + labSummarySpan("lab-text-alert", "磁盘告警")
				break
			}
		}
		return template.HTML(out)
	}
}

func (w *labSystemWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	key := w.Key
	if key == "" {
		key = w.defaultLabKey()
	}
	modes := []string{"bar", "graph", "gauge", "text"}
	metricSpecs := []labMetricSpec{
		{Key: "memory", Label: "内存", Icon: "memory-stick", AllowedModes: modes},
		{Key: "cpu", Label: "CPU", Icon: "cpu", AllowedModes: modes},
		{Key: "cores", Label: "每核", Icon: "grid-3x3", AllowedModes: []string{"bar", "heatmap", "text", "graph"}},
		{Key: "load", Label: "负载", Icon: "gauge", AllowedModes: modes},
		{Key: "disk", Label: "磁盘", Icon: "hard-drive", AllowedModes: modes},
	}
	defaultMode := "bar"
	switch w.Type {
	case "lab-cpu":
		metricSpecs = metricSpecs[1:4]
	case "lab-memory":
		metricSpecs = metricSpecs[:1]
	case "lab-disks":
		metricSpecs = metricSpecs[4:]
	default:
		modes = append([]string{"default"}, modes...)
		defaultMode = "default"
	}
	spec := labWidgetViewSpec{
		WidgetID:        w.GetID(),
		WidgetKey:       key,
		Title:           w.Title,
		AllowedModes:    modes,
		DefaultMode:     defaultMode,
		YAMLDisplay:     w.Display,
		YAMLHistory:     w.History,
		YAMLMetrics:     w.Metrics,
		YAMLShow:        w.Show,
		SupportsHistory: true,
		MetricSpecs:     metricSpecs,
	}
	resolved := resolveLabWidgetView(spec, prefs)

	var span string
	var sparkCPU, sparkMem labSparkline
	if resolved.HistoryDur == 60*time.Minute && w.cachedSparkCPU.HasData {
		span = w.cachedSpan
		sparkCPU = w.cachedSparkCPU
		sparkMem = w.cachedSparkMem
	} else {
		cVals, _, cPeak, sp := sliceLabSamples(w.HistCPU, resolved.HistoryDur)
		mVals, _, mPeak, _ := sliceLabSamples(w.HistMem, resolved.HistoryDur)
		span = sp
		sparkCPU = buildLabSparkline("CPU", fmt.Sprintf("%.1f%%", w.CPUUsage), fmt.Sprintf("峰值 %.0f%%", cPeak), "0–100%", cVals, 0, 100, 0, "", false)
		sparkCPU.Icon = "cpu"
		sparkMem = buildLabSparkline("内存", fmt.Sprintf("%.1f GB", w.MemUsedGB), fmt.Sprintf("峰值 %.0f%%", mPeak), fmt.Sprintf("0–%.0f GB", w.MemTotalGB), mVals, 0, 100, w.MemWarnPct, fmt.Sprintf("%.0f%%", w.MemWarnPct), w.MemAlert)
		sparkMem.Icon = "memory-stick"
	}

	var items []labMetricItem
	if resolved.UseCustomFlow {
		for _, mk := range resolved.Show {
			items = append(items, w.buildSystemMetricItems(mk, resolved.MetricModes[mk], resolved.HistoryDur)...)
		}
		items = layoutLabMetricFlow(items)
	}

	vm := labSystemViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(labWidgetDefaultIcon(w.Type), "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildSystemSummary(w),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		Available:     w.Available,
		Section:       key,
		ShowCPUInfo:   defaultMode == "default" || w.Type == "lab-cpu",
		Stale:         w.Stale,
		CPUUsage:      w.CPUUsage,
		CPUUsagePct:   w.CPUUsagePct,
		Cores:         w.Cores,
		CoreCount:     w.CoreCount,
		MaxCoreIndex:  w.MaxCoreIndex,
		MaxCoreUsage:  w.MaxCoreUsage,
		Load1:         w.Load1,
		Load5:         w.Load5,
		Load15:        w.Load15,
		MemUsedGB:     w.MemUsedGB,
		MemTotalGB:    w.MemTotalGB,
		MemAvailGB:    w.MemAvailGB,
		MemUsedPct:    w.MemUsedPct,
		MemWarnPct:    w.MemWarnPct,
		MemAlert:      w.MemAlert,
		MemLockWarn:   w.MemLockWarn,
		UptimeText:    w.UptimeText,
		TempAvailable: w.TempAvailable,
		TempSummary:   w.TempSummary,
		Disks:         w.Disks,
		HistorySpan:   span,
		SparkCPU:      sparkCPU,
		SparkMem:      sparkMem,
		DisplayMode:   resolved.Display,
		HistoryWindow: resolved.History,
		UseCustomFlow: resolved.UseCustomFlow,
		MetricItems:   items,
	}
	return executeTemplateIsolated(labSystemTemplate, vm)
}

func (w *labSystemWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}

// ============================================================================
// 3. lab-agents widget (Running AI Agent Processes + Main Sessions with Subagent Folding)
// ============================================================================

type labAgentProcess struct {
	PID         int
	Kind        string
	KindLabel   string
	Mode        string
	ModeLabel   string
	Model       string
	StartedAt   int64
	ElapsedText string
}

type labAgentSession struct {
	Kind          string
	KindLabel     string
	ID            string
	ShortID       string
	ModifiedAt    int64
	RelativeText  string
	SizeText      string
	SubagentCount int
	IsRecent      bool
	Events        []labAgentEvent
	Children      []labAgentSession
}

type labAgentsWidget struct {
	widgetBase        `yaml:",inline"`
	Key               string            `yaml:"id"`
	URL               string            `yaml:"url"`
	Display           string            `yaml:"display"`
	MaxSessions       int               `yaml:"max-sessions"`
	Available         bool              `yaml:"-"`
	Stale             bool              `yaml:"-"`
	Processes         []labAgentProcess `yaml:"-"`
	Sessions          []labAgentSession `yaml:"-"`
	ExtraSessions     []labAgentSession `yaml:"-"`
	DetachedChildren  []labAgentSession `yaml:"-"`
	TotalSubagents    int               `yaml:"-"`
	TotalMainSessions int               `yaml:"-"`
}

func (w *labAgentsWidget) defaultLabKey() string { return "agents" }
func (w *labAgentsWidget) getLabKey() string     { return w.Key }
func (w *labAgentsWidget) setLabKey(k string)    { w.Key = k }

func formatAgentKind(kind string) string {
	switch strings.ToLower(kind) {
	case "claude":
		return "Claude"
	case "agy":
		return "Antigravity"
	case "codex":
		return "Codex"
	default:
		if kind == "" {
			return "Agent"
		}
		return kind
	}
}

func formatLabDisplayText(text string) string {
	return agyDisplayWordRegexp.ReplaceAllString(text, "Antigravity")
}

func (w *labAgentsWidget) initialize() error {
	w.withTitle("AI 会话").withCacheDuration(2 * time.Second)
	if w.URL == "" {
		w.URL = "http://127.0.0.1:8002/api/agents"
	}
	if w.MaxSessions <= 0 {
		w.MaxSessions = 6
	}
	return nil
}

func (w *labAgentsWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	res, _, err := fetchLabCollectorJSON(ctx, w.URL, 3*time.Second)
	if err != nil || !res.Get("available").Bool() {
		w.Available = false
		return
	}

	w.Available = true
	w.Stale = res.Get("stale").Bool()
	now := time.Now().Unix()

	procArr := res.Get("processes").Array()
	procs := make([]labAgentProcess, 0, len(procArr))
	for _, p := range procArr {
		kind := p.Get("kind").String()
		mode := p.Get("mode").String()
		model := ""
		if mRes := p.Get("model"); mRes.Exists() && mRes.Type != gjson.Null {
			model = strings.TrimSpace(mRes.String())
		}
		modeLabel := mode
		if kind == "claude" && mode == "rc" && model == "" {
			modeLabel = "远程"
		}
		startedAt := p.Get("started_at").Int()
		elapsed := p.Get("elapsed_seconds").Int()
		if elapsed <= 0 && startedAt > 0 && now > startedAt {
			elapsed = now - startedAt
		}
		procs = append(procs, labAgentProcess{
			PID:         int(p.Get("pid").Int()),
			Kind:        kind,
			KindLabel:   formatAgentKind(kind),
			Mode:        mode,
			ModeLabel:   modeLabel,
			Model:       model,
			StartedAt:   startedAt,
			ElapsedText: formatDurationCN(elapsed),
		})
	}
	w.Processes = procs

	// Keep child events alongside their parent even when the parent is idle.
	sessArr := res.Get("sessions").Array()
	subagentCounts := make(map[string]int)
	childActivity := make(map[string][]labAgentSession)
	totalSubagents := 0
	var mainSessions []labAgentSession
	var detached []labAgentSession
	for _, s := range sessArr {
		session := parseLabAgentSession(s, now)
		parentID := s.Get("parent_id").String()
		if parentID == "" && !strings.HasPrefix(session.ID, "agent-") {
			mainSessions = append(mainSessions, session)
			continue
		}
		totalSubagents++
		if parentID != "" {
			subagentCounts[parentID]++
		}
		if len(session.Events) > 0 {
			childActivity[parentID] = append(childActivity[parentID], session)
		}
	}
	for i := range mainSessions {
		session := &mainSessions[i]
		session.SubagentCount = subagentCounts[session.ID]
		session.Children = childActivity[session.ID]
		delete(childActivity, session.ID)
	}
	for _, children := range childActivity {
		detached = append(detached, children...)
	}
	sort.Slice(detached, func(i, j int) bool { return detached[i].ModifiedAt > detached[j].ModifiedAt })
	w.DetachedChildren = detached

	sort.SliceStable(mainSessions, func(i, j int) bool {
		a, b := mainSessions[i], mainSessions[j]
		activeA, activeB := a.HasEvents(), b.HasEvents()
		if activeA != activeB {
			return activeA
		}
		return a.ModifiedAt > b.ModifiedAt
	})

	w.TotalMainSessions = len(mainSessions)
	w.TotalSubagents = totalSubagents
	if len(mainSessions) > w.MaxSessions {
		extraEnd := min(w.MaxSessions+8, len(mainSessions))
		for extraEnd < len(mainSessions) && mainSessions[extraEnd].HasEvents() {
			extraEnd++
		}
		w.ExtraSessions = mainSessions[w.MaxSessions:extraEnd]
		mainSessions = mainSessions[:w.MaxSessions]
	} else {
		w.ExtraSessions = nil
	}
	w.Sessions = mainSessions
}

type labAgentsViewModel struct {
	labViewHeader
	Available         bool
	Stale             bool
	DisplayMode       string
	Processes         []labAgentProcess
	Sessions          []labAgentSession
	ExtraSessions     []labAgentSession
	DetachedChildren  []labAgentSession
	TotalSubagents    int
	TotalMainSessions int
	ClaudeCount       int
	CodexCount        int
	AgyCount          int
}

func buildAgentsSummary(w *labAgentsWidget) template.HTML {
	if !w.Available {
		return template.HTML(labSummarySpan("lab-text-alert", "暂不可用"))
	}
	return template.HTML(fmt.Sprintf("%d 进程 · %d 会话", len(w.Processes), w.TotalMainSessions))
}

func (w *labAgentsWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	key := w.Key
	if key == "" {
		key = w.defaultLabKey()
	}
	spec := labWidgetViewSpec{
		WidgetID:     w.GetID(),
		WidgetKey:    key,
		Title:        w.Title,
		AllowedModes: []string{"default", "compact", "detailed"},
		DefaultMode:  "default",
		YAMLDisplay:  w.Display,
	}
	resolved := resolveLabWidgetView(spec, prefs)

	var claudeCnt, codexCnt, agyCnt int
	for _, p := range w.Processes {
		switch strings.ToLower(p.Kind) {
		case "claude":
			claudeCnt++
		case "codex":
			codexCnt++
		case "agy":
			agyCnt++
		}
	}

	sessions := w.Sessions
	extra := w.ExtraSessions
	if resolved.Display == "compact" && len(sessions) > 4 {
		visible := 4
		for visible < len(sessions) && sessions[visible].HasEvents() {
			visible++
		}
		extra = append(append([]labAgentSession{}, sessions[visible:]...), extra...)
		sessions = sessions[:visible]
	} else if resolved.Display == "detailed" && len(extra) > 0 {
		combined := make([]labAgentSession, 0, len(sessions)+len(extra))
		combined = append(combined, sessions...)
		showExtra := len(extra)
		if showExtra > 4 {
			showExtra = 4
		}
		combined = append(combined, extra[:showExtra]...)
		sessions = combined
		extra = extra[showExtra:]
	}

	vm := labAgentsViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(labWidgetDefaultIcon(w.Type), "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildAgentsSummary(w),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		Available:         w.Available,
		Stale:             w.Stale,
		DisplayMode:       resolved.Display,
		Processes:         w.Processes,
		Sessions:          sessions,
		ExtraSessions:     extra,
		DetachedChildren:  w.DetachedChildren,
		TotalSubagents:    w.TotalSubagents,
		TotalMainSessions: w.TotalMainSessions,
		ClaudeCount:       claudeCnt,
		CodexCount:        codexCnt,
		AgyCount:          agyCnt,
	}
	return executeTemplateIsolated(labAgentsTemplate, vm)
}

func (w *labAgentsWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}

// ============================================================================
// 4. lab-usage widget (CodexBar style quota usage)
// ============================================================================

type labUsageWindow struct {
	Label     string
	Extra     bool
	Minutes   int
	Icon      string
	Available bool
	UsedPct   float64
	PctText   string
	ResetText string
	Warn      bool
	Alert     bool
	FillLevel string
	Gauge     labGauge
	Spark     labSparkline
}

type labUsageProvider struct {
	Name      string
	Kind      string
	Available bool
	Status    string
	Plan      string
	Mode      string
	Windows   []labUsageWindow
	Details   []labUsageDetail
	Pace      []labUsageDetail
}

type labUsageWidget struct {
	widgetBase     `yaml:",inline"`
	Key            string             `yaml:"id"`
	URL            string             `yaml:"url"`
	Display        string             `yaml:"display"`
	Metrics        map[string]string  `yaml:"metrics"`
	Show           []string           `yaml:"show"`
	History        string             `yaml:"history"`
	WarnPct        float64            `yaml:"warn-pct"`
	AlertPct       float64            `yaml:"alert-pct"`
	EndpointOnline bool               `yaml:"-"`
	Stale          bool               `yaml:"-"`
	UpdatedAtText  string             `yaml:"-"`
	Providers      []labUsageProvider `yaml:"-"`
	windowRings    map[string]*labMetricRing
}

func (w *labUsageWidget) defaultLabKey() string { return "usage" }
func (w *labUsageWidget) getLabKey() string     { return w.Key }
func (w *labUsageWidget) setLabKey(k string)    { w.Key = k }

func (w *labUsageWidget) initialize() error {
	w.withTitle("额度").withCacheDuration(15 * time.Second)
	if w.URL == "" {
		w.URL = "http://127.0.0.1:8002/api/usage"
	}
	if w.WarnPct <= 0 {
		w.WarnPct = 75.0
	}
	if w.AlertPct <= 0 {
		w.AlertPct = 90.0
	}
	return nil
}

func extractUsageWindow(node gjson.Result, label string) labUsageWindow {
	win := labUsageWindow{
		Label:     label,
		Extra:     node.Get("extra").Bool(),
		Minutes:   int(node.Get("window_minutes").Int()),
		Available: false,
		PctText:   "--",
		ResetText: "等待数据",
	}
	if !node.Exists() || node.Type == gjson.Null {
		return win
	}

	// Check percentage fields
	pctFound := false
	var pct float64
	for _, key := range []string{"used_percent", "percent", "used_pct", "pct", "usage_percent", "used"} {
		r := node.Get(key)
		if r.Exists() && r.Type != gjson.Null {
			pct = r.Float()
			pctFound = true
			break
		}
	}
	if !pctFound && node.Type == gjson.Number {
		pct = node.Float()
		pctFound = true
	}

	if !pctFound {
		return win
	}

	win.Available = true
	win.UsedPct = clampPct(pct)
	win.PctText = fmt.Sprintf("%.0f%%", win.UsedPct)
	win.Alert = win.UsedPct >= 90.0
	win.Warn = !win.Alert && win.UsedPct >= 75.0

	// Check reset fields
	resetText := ""
	for _, key := range []string{"reset_at", "resets_at", "reset_time", "reset"} {
		r := node.Get(key)
		if !r.Exists() || r.Type == gjson.Null {
			continue
		}
		if r.Type == gjson.Number {
			ts := r.Int()
			if ts > 1000000000 {
				t := time.Unix(ts, 0).Local()
				delta := ts - time.Now().Unix()
				if delta > 0 {
					resetText = fmt.Sprintf("%s后重置", formatDurationCN(delta))
				} else {
					resetText = fmt.Sprintf("重置于 %s", t.Format("15:04"))
				}
				break
			}
		} else if r.Type == gjson.String {
			s := strings.TrimSpace(r.String())
			if s != "" {
				if ts, err := strconv.ParseInt(s, 10, 64); err == nil && ts > 1000000000 {
					t := time.Unix(ts, 0).Local()
					delta := ts - time.Now().Unix()
					if delta > 0 {
						resetText = fmt.Sprintf("%s后重置", formatDurationCN(delta))
					} else {
						resetText = fmt.Sprintf("重置于 %s", t.Format("15:04"))
					}
				} else if parsed, err := time.Parse(time.RFC3339, s); err == nil {
					delta := parsed.Unix() - time.Now().Unix()
					if delta > 0 {
						resetText = fmt.Sprintf("%s 后重置", formatDurationCN(delta))
					} else {
						resetText = parsed.Local().Format("01-02 15:04")
					}
				} else {
					resetText = s
				}
				break
			}
		}
	}

	if resetText == "" {
		for _, key := range []string{"resets_in_seconds", "reset_in_seconds", "reset_in_s", "ttl_seconds"} {
			r := node.Get(key)
			if r.Exists() && r.Type == gjson.Number && r.Int() > 0 {
				resetText = formatDurationCN(r.Int()) + "后重置"
				break
			}
		}
	}
	if resetText == "" {
		resetText = "周期内"
	}
	win.ResetText = resetText
	return win
}

// usageWindowLabel turns codexbar's window label and length into a short Chinese label.
func usageWindowLabel(label string, minutes int) string {
	span := ""
	switch minutes {
	case 300:
		span = "5 小时"
	case 10080:
		span = "每周"
	default:
		if minutes > 0 {
			span = formatDurationCN(int64(minutes) * 60)
		}
	}
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "", "session", "weekly", "primary", "secondary":
		if span == "" {
			return label
		}
		return span
	case "gemini models":
		label = "Gemini"
	case "claude and gpt":
		label = "Claude 和 GPT"
	default:
		for _, suffix := range []string{" 5-hour", " weekly"} {
			if strings.HasSuffix(strings.ToLower(label), suffix) {
				label = label[:len(label)-len(suffix)]
				break
			}
		}
	}
	if span == "" {
		return label
	}
	return label + " · " + span
}

// buildUsageProvider reads one provider object from /api/usage. It prefers the labelled
// `windows` list (from codexbar) and falls back to five_hour / weekly.
func buildUsageProvider(node gjson.Result, name, kind string) labUsageProvider {
	p := labUsageProvider{Name: name, Kind: kind, Plan: node.Get("plan").String()}
	p.Details, p.Pace = labQuotaDetails(node)
	if n := node.Get("name").String(); n != "" {
		p.Name = formatLabDisplayText(n)
	}
	primaryWindows := make(map[int]bool)
	for _, window := range node.Get("windows").Array() {
		label := window.Get("label").String()
		minutes := int(window.Get("window_minutes").Int())
		win := extractUsageWindow(window, usageWindowLabel(label, minutes))
		p.Windows = append(p.Windows, win)
		agyPrimary := kind == "agy" && slices.Contains([]string{"gemini 5-hour", "gemini weekly", "gemini models"}, strings.ToLower(label))
		if win.Available && (!win.Extra || agyPrimary) {
			primaryWindows[minutes] = true
		}
	}
	for _, pair := range []struct {
		key, label string
		minutes    int
	}{{"five_hour", "5 小时", 300}, {"weekly", "每周", 10080}} {
		if r := node.Get(pair.key); !primaryWindows[pair.minutes] && r.Exists() && r.Type != gjson.Null {
			win := extractUsageWindow(r, pair.label)
			win.Minutes = pair.minutes
			p.Windows = append(p.Windows, win)
		}
	}
	p.Available = len(p.Details) > 0 || len(p.Pace) > 0
	for _, win := range p.Windows {
		if win.Available {
			p.Available = true
		}
	}
	switch {
	case !p.Available:
		p.Status = "不可用"
		if e := node.Get("error").String(); e == "no local usage source" {
			p.Status = "本地无数据"
		}
	case node.Get("stale").Bool():
		p.Status = "数据过期"
	default:
		p.Status = "实时"
		if src := node.Get("source").String(); src != "" {
			p.Status = formatLabDisplayText(src) // e.g. "codexbar" or "Antigravity /usage"
		}
	}
	return p
}

func (w *labUsageWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	res, status, err := fetchLabCollectorJSON(ctx, w.URL, 2500*time.Millisecond)
	if err != nil || status == http.StatusNotFound {
		w.EndpointOnline = false
		w.Providers = []labUsageProvider{{Name: "额度", Kind: "none", Status: "采集器没有响应"}}
		return
	}

	w.EndpointOnline = true
	w.Stale = res.Get("stale").Bool()
	if upd := res.Get("updated_at").Int(); upd > 0 {
		w.UpdatedAtText = formatRelativeTimeCN(upd)
	}
	w.Providers = []labUsageProvider{
		buildUsageProvider(res.Get("claude"), "Claude Code", "claude"),
		buildUsageProvider(res.Get("codex"), "Codex", "codex"),
		buildUsageProvider(res.Get("agy"), "Antigravity", "agy"),
	}

	// Record rolling samples per window so `graph` display has real historical curves
	sampleTS := res.Get("updated_at").Int()
	if sampleTS <= 0 {
		sampleTS = time.Now().Unix()
	}
	if w.windowRings == nil {
		w.windowRings = make(map[string]*labMetricRing)
	}
	for pi := range w.Providers {
		p := &w.Providers[pi]
		for wi := range p.Windows {
			win := &p.Windows[wi]
			win.Alert = win.Available && win.UsedPct >= w.AlertPct
			win.Warn = win.Available && !win.Alert && win.UsedPct >= w.WarnPct
			if win.Minutes == 10080 || strings.Contains(win.Label, "周") {
				win.Icon = "hourglass"
			} else {
				win.Icon = "timer"
			}
			if win.Available {
				rk := p.Kind + ":" + win.Label
				ring := w.windowRings[rk]
				if ring == nil {
					ring = &labMetricRing{}
					w.windowRings[rk] = ring
				}
				ring.Push(sampleTS, win.UsedPct)
			}
		}
	}
}

type labUsageViewModel struct {
	labViewHeader
	EndpointOnline bool
	Stale          bool
	UpdatedAtText  string
	AlertPct       float64
	WarnPct        float64
	DisplayMode    string
	HistoryWindow  string
	Providers      []labUsageProvider
}

func buildUsageSummary(online bool, providers []labUsageProvider) template.HTML {
	if !online {
		return template.HTML(labSummarySpan("lab-text-alert", "暂不可用"))
	}
	parts := make([]string, 0, 2)
	for _, p := range providers {
		if !p.Available || len(p.Windows) == 0 {
			continue
		}
		var best *labUsageWindow
		for i := range p.Windows {
			win := &p.Windows[i]
			if !win.Available {
				continue
			}
			if best == nil || win.UsedPct > best.UsedPct {
				best = win
			}
		}
		if best == nil {
			continue
		}
		label := p.Name
		if label == "Claude Code" {
			label = "Claude"
		}
		cls := ""
		if best.Alert {
			cls = "lab-text-alert"
		} else if best.Warn {
			cls = "lab-text-warn"
		}
		parts = append(parts, template.HTMLEscapeString(label)+" "+labSummarySpan(cls, best.PctText))
		if len(parts) >= 2 {
			break
		}
	}
	if len(parts) == 0 {
		return "暂无额度"
	}
	return template.HTML(strings.Join(parts, " · "))
}

func (w *labUsageWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	key := w.Key
	if key == "" {
		key = w.defaultLabKey()
	}
	spec := labWidgetViewSpec{
		WidgetID:        w.GetID(),
		WidgetKey:       key,
		Title:           w.Title,
		AllowedModes:    []string{"bar", "graph", "gauge", "text"},
		DefaultMode:     "bar",
		YAMLDisplay:     w.Display,
		YAMLHistory:     w.History,
		YAMLMetrics:     w.Metrics,
		YAMLShow:        w.Show,
		SupportsHistory: true,
		MetricSpecs: []labMetricSpec{
			{Key: "claude", Label: "Claude Code", Icon: "brand-claude", AllowedModes: []string{"bar", "graph", "gauge", "text"}},
			{Key: "codex", Label: "Codex", Icon: "brand-codex", AllowedModes: []string{"bar", "graph", "gauge", "text"}},
			{Key: "agy", Label: "Antigravity", Icon: "brand-agy", AllowedModes: []string{"bar", "graph", "gauge", "text"}},
		},
	}
	resolved := resolveLabWidgetView(spec, prefs)

	byKind := make(map[string]labUsageProvider, len(w.Providers))
	for _, p := range w.Providers {
		byKind[p.Kind] = p
	}

	var providers []labUsageProvider
	if !w.EndpointOnline {
		providers = append(providers, w.Providers...)
	} else {
		for _, pk := range resolved.Show {
			p, ok := byKind[pk]
			if !ok {
				continue
			}
			pMode := resolved.MetricModes[pk]
			if pMode == "" {
				pMode = resolved.Display
			}
			p.Mode = pMode
			wins := make([]labUsageWindow, len(p.Windows))
			for i, win := range p.Windows {
				fill := "accent"
				if !win.Available {
					fill = "neutral"
				} else if win.Alert {
					fill = "alert"
				} else if win.Warn {
					fill = "warn"
				}
				win.FillLevel = fill
				if pMode == "gauge" {
					win.Gauge = buildLabGauge(win.UsedPct, fill, true, w.AlertPct, fmt.Sprintf("警戒 %.0f%%", w.AlertPct))
				} else if pMode == "graph" {
					var vals []float64
					var peak float64
					if r := w.windowRings[p.Kind+":"+win.Label]; r != nil {
						vals, _, peak, _ = sliceLabSamples(r.Snapshot(), resolved.HistoryDur)
					}
					if len(vals) == 0 && win.Available {
						vals = []float64{win.UsedPct}
						peak = win.UsedPct
					}
					win.Spark = buildLabSparkline(win.Label, win.PctText, fmt.Sprintf("峰值 %.0f%%", peak), "0–100%", vals, 0, 100, w.AlertPct, fmt.Sprintf("%.0f%%", w.AlertPct), win.Alert)
					win.Spark.Icon = win.Icon
				}
				wins[i] = win
			}
			p.Windows = wins
			providers = append(providers, p)
		}
	}

	vm := labUsageViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(labWidgetDefaultIcon(w.Type), "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildUsageSummary(w.EndpointOnline, providers),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		EndpointOnline: w.EndpointOnline,
		Stale:          w.Stale,
		UpdatedAtText:  w.UpdatedAtText,
		AlertPct:       w.AlertPct,
		WarnPct:        w.WarnPct,
		DisplayMode:    resolved.Display,
		HistoryWindow:  resolved.History,
		Providers:      providers,
	}
	return executeTemplateIsolated(labUsageTemplate, vm)
}

func (w *labUsageWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}

// ============================================================================
// 5. lab-tmux widget (tmux sessions with windows, panes, commands & tail)
// ============================================================================

type labTmuxPane struct {
	Target  string
	Index   int
	Active  bool
	Command string
	Path    string
}

type labTmuxWindow struct {
	Index  int
	Name   string
	Active bool
	Panes  []labTmuxPane
}

type labTmuxSession struct {
	Name         string
	Role         string
	Windows      int
	PaneCount    int
	Attached     bool
	CreatedAt    int64
	CreatedText  string
	ActivityAt   int64
	ActivityText string
	ActiveTarget string
	ActiveCmd    string
	ActivePath   string
	LastLine     string
	TailLines    []string
	WindowList   []labTmuxWindow
	IsProtected  bool
}

// labHomeDir is shortened to "~" in paths shown on the page.
var labHomeDir, _ = os.UserHomeDir()

func compactLabHomePath(path string) string {
	path = strings.TrimSpace(path)
	switch {
	case path == "":
		return ""
	case labHomeDir != "" && path == labHomeDir:
		return "~"
	case labHomeDir != "" && strings.HasPrefix(path, labHomeDir+"/"):
		return "~/" + strings.TrimPrefix(path, labHomeDir+"/")
	default:
		return path
	}
}

func parseLabTmuxWindows(arr []gjson.Result) ([]labTmuxWindow, int, string, string, string) {
	if len(arr) == 0 {
		return nil, 0, "", "", ""
	}
	windows := make([]labTmuxWindow, 0, len(arr))
	paneCount := 0
	var activeTarget, activeCmd, activePath string
	var fallbackTarget, fallbackCmd, fallbackPath string

	for _, wj := range arr {
		wIdx := int(wj.Get("index").Int())
		wActive := wj.Get("active").Bool()
		win := labTmuxWindow{
			Index:  wIdx,
			Name:   strings.TrimSpace(wj.Get("name").String()),
			Active: wActive,
		}
		for _, pj := range wj.Get("panes").Array() {
			pIdx := int(pj.Get("index").Int())
			pActive := pj.Get("active").Bool()
			target := fmt.Sprintf("%d.%d", wIdx, pIdx)
			cmd := strings.TrimSpace(pj.Get("command").String())
			path := compactLabHomePath(pj.Get("path").String())
			win.Panes = append(win.Panes, labTmuxPane{
				Target:  target,
				Index:   pIdx,
				Active:  pActive,
				Command: cmd,
				Path:    path,
			})
			paneCount++
			if fallbackTarget == "" {
				fallbackTarget, fallbackCmd, fallbackPath = target, cmd, path
			}
			if (wActive && pActive) || (activeTarget == "" && (wActive || pActive)) {
				activeTarget, activeCmd, activePath = target, cmd, path
			}
		}
		windows = append(windows, win)
	}
	if activeTarget == "" {
		activeTarget, activeCmd, activePath = fallbackTarget, fallbackCmd, fallbackPath
	}
	return windows, paneCount, activeTarget, activeCmd, activePath
}

func extractLabTmuxTailPreview(paneRes gjson.Result, maxLines int) ([]string, string) {
	lines := labLiveLines(paneRes)
	if len(lines) == 0 {
		return nil, ""
	}
	var lastLine string
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(strings.ReplaceAll(lines[i], "\r", ""))
		if trimmed != "" {
			lastLine = trimmed
			break
		}
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines, lastLine
}

type labTmuxWidget struct {
	widgetBase    `yaml:",inline"`
	Key           string           `yaml:"id"`
	URL           string           `yaml:"url"`
	Display       string           `yaml:"display"`
	Available     bool             `yaml:"-"`
	Stale         bool             `yaml:"-"`
	Roles         []labTmuxRole    `yaml:"roles"`
	Sessions      []labTmuxSession `yaml:"-"`
	AttachedCount int              `yaml:"-"`
}

func (w *labTmuxWidget) defaultLabKey() string { return "tmux" }
func (w *labTmuxWidget) getLabKey() string     { return w.Key }
func (w *labTmuxWidget) setLabKey(k string)    { w.Key = k }

// labTmuxRole labels a tmux session in the tmux and live widgets.
// Configure it on any lab-tmux widget:
//
//	roles:
//	  - session: train
//	    label: Training
//	    pinned: true
type labTmuxRole struct {
	Session string `yaml:"session"`
	Label   string `yaml:"label"`
	Pinned  bool   `yaml:"pinned"`
}

var (
	labTmuxRolesMu sync.RWMutex
	labTmuxRoles   = map[string]labTmuxRole{}
)

func registerTmuxRoles(roles []labTmuxRole) {
	labTmuxRolesMu.Lock()
	defer labTmuxRolesMu.Unlock()
	for _, r := range roles {
		if r.Session != "" {
			labTmuxRoles[r.Session] = r
		}
	}
}

func lookupTmuxRole(name string) (string, bool) {
	labTmuxRolesMu.RLock()
	defer labTmuxRolesMu.RUnlock()
	r, ok := labTmuxRoles[name]
	if !ok {
		return "", false
	}
	return r.Label, r.Pinned
}

func (w *labTmuxWidget) initialize() error {
	registerTmuxRoles(w.Roles)
	w.withTitle("tmux").withCacheDuration(5 * time.Second)
	if w.URL == "" {
		w.URL = "http://127.0.0.1:8002/api/tmux"
	}
	return nil
}

func (w *labTmuxWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	res, _, err := fetchLabCollectorJSON(ctx, w.URL, 3*time.Second)
	if err != nil || !res.Get("available").Bool() {
		w.Available = false
		return
	}

	w.Available = true
	w.Stale = res.Get("stale").Bool()

	arr := res.Get("sessions").Array()
	sessions := make([]labTmuxSession, 0, len(arr))
	attachedCount := 0

	for _, s := range arr {
		name := s.Get("session_name").String()
		role, protected := lookupTmuxRole(name)
		attached := s.Get("attached").Int() > 0
		if attached {
			attachedCount++
		}
		created := s.Get("created").Int()
		activity := s.Get("activity").Int()
		windows, paneCount, activeTarget, activeCmd, activePath := parseLabTmuxWindows(s.Get("window_list").Array())
		tailLines, lastLine := extractLabTmuxTailPreview(s.Get("pane"), 12)
		var activityText string
		if activity > 0 {
			activityText = formatRelativeTimeCN(activity)
		}
		sessions = append(sessions, labTmuxSession{
			Name:         name,
			Role:         role,
			Windows:      int(s.Get("windows").Int()),
			PaneCount:    paneCount,
			Attached:     attached,
			CreatedAt:    created,
			CreatedText:  formatRelativeTimeCN(created),
			ActivityAt:   activity,
			ActivityText: activityText,
			ActiveTarget: activeTarget,
			ActiveCmd:    activeCmd,
			ActivePath:   activePath,
			LastLine:     lastLine,
			TailLines:    tailLines,
			WindowList:   windows,
			IsProtected:  protected,
		})
	}

	w.Sessions = sessions
	w.AttachedCount = attachedCount
}

type labTmuxViewModel struct {
	labViewHeader
	Available     bool
	Stale         bool
	DisplayMode   string
	Sessions      []labTmuxSession
	AttachedCount int
}

func buildTmuxSummary(w *labTmuxWidget) template.HTML {
	if !w.Available {
		return template.HTML(labSummarySpan("lab-text-alert", "暂不可用"))
	}
	return template.HTML(fmt.Sprintf("%d 会话 · %d 已连", len(w.Sessions), w.AttachedCount))
}

func (w *labTmuxWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	key := w.Key
	if key == "" {
		key = w.defaultLabKey()
	}
	spec := labWidgetViewSpec{
		WidgetID:     w.GetID(),
		WidgetKey:    key,
		Title:        w.Title,
		AllowedModes: []string{"default", "compact", "detailed"},
		DefaultMode:  "default",
		YAMLDisplay:  w.Display,
	}
	resolved := resolveLabWidgetView(spec, prefs)

	vm := labTmuxViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(labWidgetDefaultIcon(w.Type), "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildTmuxSummary(w),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		Available:     w.Available,
		Stale:         w.Stale,
		DisplayMode:   resolved.Display,
		Sessions:      w.Sessions,
		AttachedCount: w.AttachedCount,
	}
	return executeTemplateIsolated(labTmuxTemplate, vm)
}

func (w *labTmuxWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}

func (a *application) labTmuxCollectorURL() string {
	for _, w := range a.widgetByID {
		if tw, ok := w.(*labTmuxWidget); ok && tw.URL != "" {
			return tw.URL
		}
	}
	return "http://127.0.0.1:8002/api/tmux"
}

func (a *application) handleLabTmuxTailRequest(w http.ResponseWriter, r *http.Request) {
	if a.handleUnauthorizedResponse(w, r, showUnauthorizedJSON) {
		return
	}

	session := strings.TrimSpace(r.URL.Query().Get("session"))
	if !labTmuxSessionRe.MatchString(session) {
		http.Error(w, "invalid tmux session", http.StatusBadRequest)
		return
	}

	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	if pane != "" && !labTmuxPaneRe.MatchString(pane) {
		http.Error(w, "invalid tmux pane", http.StatusBadRequest)
		return
	}

	lines := 30
	if rawLines := strings.TrimSpace(r.URL.Query().Get("lines")); rawLines != "" {
		parsed, err := strconv.Atoi(rawLines)
		if err != nil {
			http.Error(w, "invalid lines parameter", http.StatusBadRequest)
			return
		}
		lines = min(max(parsed, 1), 100)
	}

	baseURL := strings.TrimRight(a.labTmuxCollectorURL(), "/")
	query := url.Values{"lines": {strconv.Itoa(lines)}}
	if pane != "" {
		query.Set("pane", pane)
	}
	targetURL := fmt.Sprintf("%s/%s/tail?%s", baseURL, url.PathEscape(session), query.Encode())

	res, _, err := fetchLabCollectorJSON(r.Context(), targetURL, 2*time.Second)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_name": session,
			"pane":         pane,
			"tail":         []string{},
			"error":        "collector unavailable",
		})
		return
	}

	cleaned := labLiveLines(res)
	outPane := res.Get("pane").String()
	if outPane == "" {
		outPane = pane
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"session_name": session,
		"pane":         outPane,
		"tail":         cleaned,
		"line_count":   len(cleaned),
		"stale":        res.Get("stale").Bool(),
	})
}

// ============================================================================
// 6. lab-services widget (Portal Service Cards grouped by task)
// ============================================================================

type labServiceItem struct {
	Title       string        `yaml:"title"`
	Description string        `yaml:"description"`
	URL         string        `yaml:"url"`
	CheckURL    string        `yaml:"check-url"`
	Icon        string        `yaml:"icon"`
	Optional    bool          `yaml:"optional"`
	SameTab     bool          `yaml:"same-tab"`
	Timeout     durationField `yaml:"timeout"`

	// Computed fields
	Port        string        `yaml:"-"`
	PathBadge   string        `yaml:"-"`
	IconSVG     template.HTML `yaml:"-"`
	Online      bool          `yaml:"-"`
	StatusText  string        `yaml:"-"`
	StatusClass string        `yaml:"-"` // "online", "offline-calm", "offline-error"
	LatencyMs   int64         `yaml:"-"`
}

type labServiceGroup struct {
	Title    string           `yaml:"title"`
	Services []labServiceItem `yaml:"services"`
}

type labServicesWidget struct {
	widgetBase    `yaml:",inline"`
	Key           string            `yaml:"id"`
	Display       string            `yaml:"display"`
	Groups        []labServiceGroup `yaml:"groups"`
	Services      []labServiceItem  `yaml:"services"`
	TotalCount    int               `yaml:"-"`
	OnlineCount   int               `yaml:"-"`
	defaultGroups []labServiceGroup
	storePath     string
	mu            sync.Mutex
}

func (w *labServicesWidget) defaultLabKey() string { return "services" }
func (w *labServicesWidget) getLabKey() string     { return w.Key }
func (w *labServicesWidget) setLabKey(k string)    { w.Key = k }

func labServiceIconSVG(name string) template.HTML {
	return renderLabIcon(name, "lab-svc-icon")
}

func enrichLabServiceItem(item *labServiceItem) {
	item.IconSVG = labServiceIconSVG(item.Icon)
	if parsed, err := url.Parse(item.URL); err == nil {
		port := parsed.Port()
		path := parsed.Path
		if path == "" {
			path = "/"
		}
		item.Port = port
		if port != "" {
			if path != "/" {
				item.PathBadge = fmt.Sprintf("%s%s", port, path)
			} else {
				item.PathBadge = port
			}
		} else {
			item.PathBadge = path
		}
	}
	if item.CheckURL == "" {
		item.CheckURL = item.URL
	}
}

func (w *labServicesWidget) initialize() error {
	w.withTitle("门户服务").withCacheDuration(15 * time.Second)
	if len(w.Groups) == 0 && len(w.Services) > 0 {
		w.Groups = []labServiceGroup{
			{
				Title:    "",
				Services: w.Services,
			},
		}
	}
	for gi := range w.Groups {
		for si := range w.Groups[gi].Services {
			enrichLabServiceItem(&w.Groups[gi].Services[si])
		}
	}
	w.defaultGroups = cloneLabServiceGroups(w.Groups)
	w.syncFromStoreOrDefault()
	return nil
}

func (w *labServicesWidget) syncFromStoreOrDefault() {
	w.mu.Lock()
	defer w.mu.Unlock()

	var target []labServiceGroup
	if w.storePath != "" {
		if doc, ok, err := readLabServicesStore(w.storePath); err == nil && ok {
			target = savedToLabServiceGroups(doc.Groups)
		}
	}
	if target == nil {
		if len(w.defaultGroups) == 0 {
			return
		}
		target = cloneLabServiceGroups(w.defaultGroups)
	}

	prevByURL := make(map[string]labServiceItem, w.TotalCount)
	for _, g := range w.Groups {
		for _, svc := range g.Services {
			prevByURL[svc.URL] = svc
		}
	}
	online := 0
	total := 0
	for gi := range target {
		for si := range target[gi].Services {
			total++
			if prev, ok := prevByURL[target[gi].Services[si].URL]; ok && prev.StatusText != "" {
				target[gi].Services[si].Online = prev.Online
				target[gi].Services[si].StatusText = prev.StatusText
				target[gi].Services[si].StatusClass = prev.StatusClass
				target[gi].Services[si].LatencyMs = prev.LatencyMs
				if prev.Online {
					online++
				}
			}
		}
	}
	w.Groups = target
	w.TotalCount = total
	if total == 0 || len(prevByURL) > 0 {
		w.OnlineCount = online
	}
}

func (w *labServicesWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	w.syncFromStoreOrDefault()

	w.mu.Lock()
	groupsSnap := cloneLabServiceGroups(w.Groups)
	w.mu.Unlock()

	type indexPair struct {
		gi, si int
		req    SiteStatusRequest
	}
	var pairs []indexPair
	for gi := range groupsSnap {
		for si := range groupsSnap[gi].Services {
			svc := &groupsSnap[gi].Services[si]
			timeout := svc.Timeout
			if timeout <= 0 {
				timeout = durationField(2 * time.Second)
			}
			pairs = append(pairs, indexPair{
				gi: gi,
				si: si,
				req: SiteStatusRequest{
					DefaultURL: svc.URL,
					CheckURL:   svc.CheckURL,
					Timeout:    timeout,
				},
			})
		}
	}

	var wg sync.WaitGroup
	results := make([]siteStatus, len(pairs))
	for i := range pairs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := pairs[idx].req
			st, _ := fetchSiteStatusTask(&req)
			results[idx] = st
		}(i)
	}
	wg.Wait()

	onlineCount := 0
	for i, p := range pairs {
		svc := &groupsSnap[p.gi].Services[p.si]
		st := results[i]
		ms := st.ResponseTime.Milliseconds()
		if ms < 1 && st.Error == nil {
			ms = 1
		}
		svc.LatencyMs = ms
		if st.Error == nil && st.Code >= 200 && st.Code < 400 {
			svc.Online = true
			onlineCount++
			svc.StatusText = "在线"
			svc.StatusClass = "online"
		} else {
			svc.Online = false
			if svc.Optional {
				svc.StatusText = "未启动"
				svc.StatusClass = "offline-calm"
			} else if st.TimedOut {
				svc.StatusText = "超时"
				svc.StatusClass = "offline-error"
			} else {
				svc.StatusText = "离线"
				svc.StatusClass = "offline-error"
			}
		}
	}

	w.mu.Lock()
	w.Groups = groupsSnap
	w.TotalCount = len(pairs)
	w.OnlineCount = onlineCount
	w.mu.Unlock()
}

type labServicesViewModel struct {
	labViewHeader
	DisplayMode string
	Groups      []labServiceGroup
	TotalCount  int
	OnlineCount int
}

func buildServicesSummary(w *labServicesWidget) template.HTML {
	if w.TotalCount == 0 {
		return ""
	}
	cls := ""
	if w.OnlineCount == 0 {
		cls = "lab-text-warn"
	}
	return template.HTML("在线 " + labSummarySpan(cls, fmt.Sprintf("%d/%d", w.OnlineCount, w.TotalCount)))
}

func (w *labServicesWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	key := w.Key
	if key == "" {
		key = w.defaultLabKey()
	}
	spec := labWidgetViewSpec{
		WidgetID:     w.GetID(),
		WidgetKey:    key,
		Title:        w.Title,
		AllowedModes: []string{"default", "compact", "detailed"},
		DefaultMode:  "default",
		YAMLDisplay:  w.Display,
	}
	resolved := resolveLabWidgetView(spec, prefs)

	w.mu.Lock()
	groupsSnap := cloneLabServiceGroups(w.Groups)
	total := w.TotalCount
	online := w.OnlineCount
	w.mu.Unlock()

	vm := labServicesViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(labWidgetDefaultIcon(w.Type), "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildServicesSummary(w),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		DisplayMode: resolved.Display,
		Groups:      groupsSnap,
		TotalCount:  total,
		OnlineCount: online,
	}
	return executeTemplateIsolated(labServicesTemplate, vm)
}

func (w *labServicesWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}

// ============================================================================
// 8. lab-tensorboard widget (TensorBoard link and runs)
// ============================================================================

type labTBRun struct {
	Name         string
	ModifiedAt   int64
	RelativeText string
	EventFiles   int
	SizeText     string
	ScalarsAvail bool
}

type labTensorboardWidget struct {
	widgetBase `yaml:",inline"`
	Key        string     `yaml:"id"`
	URL        string     `yaml:"url"`
	Display    string     `yaml:"display"`
	TBURL      string     `yaml:"tb-url"`
	TBCheckURL string     `yaml:"tb-check-url"`
	Available  bool       `yaml:"-"`
	Stale      bool       `yaml:"-"`
	TBOnline   bool       `yaml:"-"`
	Runs       []labTBRun `yaml:"-"`
}

func (w *labTensorboardWidget) defaultLabKey() string { return "tensorboard" }
func (w *labTensorboardWidget) getLabKey() string     { return w.Key }
func (w *labTensorboardWidget) setLabKey(k string)    { w.Key = k }

func (w *labTensorboardWidget) initialize() error {
	w.withTitle("TensorBoard").withCacheDuration(15 * time.Second)
	if w.URL == "" {
		w.URL = "http://127.0.0.1:8002/api/tensorboard"
	}
	if w.TBURL == "" {
		w.TBURL = "http://localhost:6006/"
	}
	if w.TBCheckURL == "" {
		w.TBCheckURL = w.TBURL
	}
	return nil
}

func (w *labTensorboardWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	// Check :6006 online status concurrently with fetching /api/tensorboard
	var wg sync.WaitGroup
	var tbOnline bool
	wg.Add(1)
	go func() {
		defer wg.Done()
		st, _ := fetchSiteStatusTask(&SiteStatusRequest{
			DefaultURL: w.TBURL,
			CheckURL:   w.TBCheckURL,
			Timeout:    durationField(1500 * time.Millisecond),
		})
		tbOnline = st.Error == nil && st.Code >= 200 && st.Code < 400
	}()

	res, _, err := fetchLabCollectorJSON(ctx, w.URL, 3*time.Second)
	wg.Wait()
	w.TBOnline = tbOnline

	if err != nil || !res.Get("available").Bool() {
		w.Available = false
		return
	}

	w.Available = true
	w.Stale = res.Get("stale").Bool()

	runsArr := res.Get("runs").Array()
	runs := make([]labTBRun, 0, len(runsArr))
	for _, r := range runsArr {
		modified := r.Get("modified_at").Int()
		runs = append(runs, labTBRun{
			Name:         r.Get("name").String(),
			ModifiedAt:   modified,
			RelativeText: formatRelativeTimeCN(modified),
			EventFiles:   int(r.Get("event_files").Int()),
			SizeText:     formatBytesShort(r.Get("total_size").Float()),
			ScalarsAvail: r.Get("scalars_available").Bool(),
		})
	}

	w.Runs = runs
}

type labTensorboardViewModel struct {
	labViewHeader
	Available   bool
	Stale       bool
	DisplayMode string
	TBURL       string
	TBOnline    bool
	Runs        []labTBRun
}

func buildTensorboardSummary(w *labTensorboardWidget) template.HTML {
	status := "6006 未启动"
	cls := ""
	if w.TBOnline {
		status = "6006 在线"
		cls = "lab-text-ok"
	}
	return template.HTML(fmt.Sprintf("%s · %d 记录", labSummarySpan(cls, status), len(w.Runs)))
}

func (w *labTensorboardWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	key := w.Key
	if key == "" {
		key = w.defaultLabKey()
	}
	spec := labWidgetViewSpec{
		WidgetID:     w.GetID(),
		WidgetKey:    key,
		Title:        w.Title,
		AllowedModes: []string{"default", "compact", "detailed"},
		DefaultMode:  "default",
		YAMLDisplay:  w.Display,
	}
	resolved := resolveLabWidgetView(spec, prefs)

	vm := labTensorboardViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(labWidgetDefaultIcon(w.Type), "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildTensorboardSummary(w),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		Available:   w.Available,
		Stale:       w.Stale,
		DisplayMode: resolved.Display,
		TBURL:       w.TBURL,
		TBOnline:    w.TBOnline,
		Runs:        w.Runs,
	}
	return executeTemplateIsolated(labTensorboardTemplate, vm)
}

func (w *labTensorboardWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}
