package glance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	labPrefsCookieName = "lab_prefs"
	labPrefsMaxCookie  = 8192
)

// requestAwareWidget allows Lab widgets to render per-request display preferences
// (from URL query preview params or cookies) strictly on the server without mutating
// shared widget state.
type requestAwareWidget interface {
	RenderWithPrefs(prefs *labViewPrefs) template.HTML
}

type labWidgetCookiePref struct {
	Display  string                 `json:"d,omitempty"`
	History  string                 `json:"h,omitempty"`
	Metrics  map[string]string      `json:"m,omitempty"`
	Show     []string               `json:"s,omitempty"`
	Training map[int]labTrainingRef `json:"t,omitempty"`
}

type labCookiePrefs struct {
	Widgets map[string]labWidgetCookiePref `json:"w,omitempty"`
}

type labViewPrefs struct {
	Context       context.Context
	Cookie        labCookiePrefs
	GlobalDisplay string
	GlobalHistory string
	QueryWidgets  map[string]labWidgetCookiePref
	IsURLPreview  bool
}

var (
	labAllDisplayModes = []string{"default", "bar", "graph", "text", "gauge", "heatmap", "compact", "detailed"}
	labHistoryWindows  = []string{"5m", "15m", "30m", "1h"}
)

func normalizeLabMode(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "line", "chart", "spark", "sparkline", "area":
		return "graph"
	case "bars", "meter", "meters":
		return "bar"
	case "ring", "donut", "dial", "radial":
		return "gauge"
	case "number", "num", "plain", "value":
		return "text"
	case "heat", "grid":
		return "heatmap"
	case "dense", "mini", "slim":
		return "compact"
	case "detail", "full", "expanded":
		return "detailed"
	case "auto", "hybrid":
		return "default"
	default:
		return v
	}
}

func normalizeLabHistory(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "5m", "5min":
		return "5m"
	case "15m", "15min":
		return "15m"
	case "30m", "30min":
		return "30m"
	case "1h", "60m", "60min":
		return "1h"
	default:
		return ""
	}
}

func labHistoryDuration(window string) time.Duration {
	switch normalizeLabHistory(window) {
	case "5m":
		return 5 * time.Minute
	case "15m":
		return 15 * time.Minute
	case "30m":
		return 30 * time.Minute
	default:
		return 60 * time.Minute
	}
}

func normalizeLabMetricKey(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "mem", "ram":
		return "memory"
	case "freq", "clocks", "sm":
		return "clock"
	case "temperature":
		return "temp"
	case "disks", "storage":
		return "disk"
	case "core", "per-core", "percore":
		return "cores"
	case "utilization", "gpu":
		return "util"
	case "vram_used", "gpu_mem":
		return "vram"
	default:
		return v
	}
}

func isValidLabWidgetKey(k string) bool {
	if len(k) == 0 || len(k) > 48 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

func parseLabViewPrefs(r *http.Request) *labViewPrefs {
	prefs := &labViewPrefs{
		QueryWidgets: make(map[string]labWidgetCookiePref),
	}
	if r == nil {
		return prefs
	}

	prefs.Context = r.Context()

	// 1. Parse persisted cookie
	if c, err := r.Cookie(labPrefsCookieName); err == nil && len(c.Value) > 0 && len(c.Value) <= labPrefsMaxCookie {
		raw := c.Value
		if unesc, err := url.QueryUnescape(raw); err == nil {
			raw = unesc
		}
		var cp labCookiePrefs
		if err := json.Unmarshal([]byte(raw), &cp); err == nil {
			if len(cp.Widgets) > 0 {
				clean := make(map[string]labWidgetCookiePref, len(cp.Widgets))
				for wk, wp := range cp.Widgets {
					wk = strings.ToLower(strings.TrimSpace(wk))
					if !isValidLabWidgetKey(wk) {
						continue
					}
					item := labWidgetCookiePref{
						Display:  normalizeLabMode(wp.Display),
						History:  normalizeLabHistory(wp.History),
						Training: wp.Training,
					}
					if !slices.Contains(labAllDisplayModes, item.Display) {
						item.Display = ""
					}
					if len(wp.Metrics) > 0 {
						item.Metrics = make(map[string]string, len(wp.Metrics))
						for mk, mv := range wp.Metrics {
							nmk := normalizeLabMetricKey(mk)
							nmv := normalizeLabMode(mv)
							if nmk != "" && slices.Contains(labAllDisplayModes, nmv) {
								item.Metrics[nmk] = nmv
							}
						}
					}
					if len(wp.Show) > 0 {
						for _, sm := range wp.Show {
							nsm := normalizeLabMetricKey(sm)
							if nsm != "" && !slices.Contains(item.Show, nsm) {
								item.Show = append(item.Show, nsm)
							}
						}
					}
					clean[wk] = item
				}
				prefs.Cookie.Widgets = clean
			}
		}
	}

	// 2. Parse URL query preview overrides (highest priority, never mutates cookie)
	q := r.URL.Query()
	for rawKey, vals := range q {
		if len(vals) == 0 {
			continue
		}
		val := strings.TrimSpace(vals[len(vals)-1])
		if val == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if key == "theme" {
			continue
		}
		if key == "display" {
			m := normalizeLabMode(val)
			if slices.Contains(labAllDisplayModes, m) {
				prefs.GlobalDisplay = m
				prefs.IsURLPreview = true
			}
			continue
		}
		if key == "history" {
			h := normalizeLabHistory(val)
			if h != "" {
				prefs.GlobalHistory = h
				prefs.IsURLPreview = true
			}
			continue
		}

		// Check widgetKey.field or widgetKey
		if dot := strings.IndexByte(key, '.'); dot > 0 && dot < len(key)-1 {
			wk := key[:dot]
			field := key[dot+1:]
			if !isValidLabWidgetKey(wk) {
				continue
			}
			wp := prefs.QueryWidgets[wk]
			switch field {
			case "display":
				m := normalizeLabMode(val)
				if slices.Contains(labAllDisplayModes, m) {
					wp.Display = m
					prefs.IsURLPreview = true
				}
			case "history":
				h := normalizeLabHistory(val)
				if h != "" {
					wp.History = h
					prefs.IsURLPreview = true
				}
			case "show":
				var list []string
				for _, part := range strings.Split(val, ",") {
					nm := normalizeLabMetricKey(part)
					if nm != "" && !slices.Contains(list, nm) {
						list = append(list, nm)
					}
				}
				if len(list) > 0 {
					wp.Show = list
					prefs.IsURLPreview = true
				}
			default:
				mk := normalizeLabMetricKey(field)
				mv := normalizeLabMode(val)
				if mk != "" && slices.Contains(labAllDisplayModes, mv) {
					if wp.Metrics == nil {
						wp.Metrics = make(map[string]string)
					}
					wp.Metrics[mk] = mv
					prefs.IsURLPreview = true
				}
			}
			prefs.QueryWidgets[wk] = wp
		} else if isValidLabWidgetKey(key) {
			m := normalizeLabMode(val)
			if slices.Contains(labAllDisplayModes, m) {
				wp := prefs.QueryWidgets[key]
				wp.Display = m
				prefs.QueryWidgets[key] = wp
				prefs.IsURLPreview = true
			}
		}
	}

	return prefs
}

type labMetricSpec struct {
	Key          string
	Label        string
	Icon         string
	AllowedModes []string
}

type labWidgetViewSpec struct {
	WidgetID        uint64
	WidgetKey       string
	Title           string
	AllowedModes    []string
	DefaultMode     string // fallback when YAML display is empty, e.g. "default" or "bar"
	YAMLDisplay     string
	YAMLHistory     string
	YAMLMetrics     map[string]string
	YAMLShow        []string
	SupportsHistory bool
	MetricSpecs     []labMetricSpec
}

type labResolvedView struct {
	Display        string
	History        string
	HistoryDur     time.Duration
	Show           []string
	MetricModes    map[string]string // explicit resolved mode per visible metric
	ExplicitMetric map[string]string // per-metric overrides (excluding inherited)
	UseCustomFlow  bool
	IsCustomized   bool
	CustomizeJSON  string
}

type labCustomizeMetricJSON struct {
	Key     string   `json:"k"`
	Label   string   `json:"l"`
	Icon    string   `json:"i"`
	Visible bool     `json:"v"`
	Mode    string   `json:"m"`
	Allowed []string `json:"a"`
}

type labCustomizePayload struct {
	ID         uint64                   `json:"id"`
	Key        string                   `json:"key"`
	Title      string                   `json:"title"`
	Mode       string                   `json:"mode"`
	Modes      []string                 `json:"modes"`
	History    string                   `json:"history,omitempty"`
	Histories  []string                 `json:"histories,omitempty"`
	Metrics    []labCustomizeMetricJSON `json:"metrics,omitempty"`
	Customized bool                     `json:"customized"`
	Preview    bool                     `json:"preview,omitempty"`
}

func resolveLabWidgetView(spec labWidgetViewSpec, prefs *labViewPrefs) labResolvedView {
	// 1. Base from YAML config
	baseDisplay := normalizeLabMode(spec.YAMLDisplay)
	if baseDisplay == "" || !slices.Contains(spec.AllowedModes, baseDisplay) {
		baseDisplay = spec.DefaultMode
	}

	baseHistory := normalizeLabHistory(spec.YAMLHistory)
	if baseHistory == "" {
		baseHistory = "1h"
	}

	allMetricKeys := make([]string, 0, len(spec.MetricSpecs))
	metricAllowed := make(map[string][]string, len(spec.MetricSpecs))
	for _, ms := range spec.MetricSpecs {
		allMetricKeys = append(allMetricKeys, ms.Key)
		metricAllowed[ms.Key] = ms.AllowedModes
	}

	baseShow := make([]string, 0, len(allMetricKeys))
	if len(spec.YAMLShow) > 0 {
		for _, raw := range spec.YAMLShow {
			mk := normalizeLabMetricKey(raw)
			if slices.Contains(allMetricKeys, mk) && !slices.Contains(baseShow, mk) {
				baseShow = append(baseShow, mk)
			}
		}
	}
	if len(baseShow) == 0 {
		baseShow = append(baseShow, allMetricKeys...)
	}

	baseMetricOverrides := make(map[string]string)
	for rawK, rawV := range spec.YAMLMetrics {
		mk := normalizeLabMetricKey(rawK)
		mv := normalizeLabMode(rawV)
		if allowed, ok := metricAllowed[mk]; ok && slices.Contains(allowed, mv) {
			baseMetricOverrides[mk] = mv
		}
	}

	// Copy starting state
	resolvedDisplay := baseDisplay
	resolvedHistory := baseHistory
	resolvedShow := append([]string(nil), baseShow...)
	explicitMetrics := make(map[string]string, len(baseMetricOverrides))
	for k, v := range baseMetricOverrides {
		explicitMetrics[k] = v
	}

	isCustomized := false
	isPreview := false

	applyOverride := func(ov labWidgetCookiePref) {
		if ov.Display != "" && slices.Contains(spec.AllowedModes, ov.Display) {
			resolvedDisplay = ov.Display
			isCustomized = true
		}
		if ov.History != "" && spec.SupportsHistory {
			resolvedHistory = ov.History
			isCustomized = true
		}
		if len(ov.Show) > 0 && len(allMetricKeys) > 0 {
			var filtered []string
			for _, mk := range ov.Show {
				if slices.Contains(allMetricKeys, mk) && !slices.Contains(filtered, mk) {
					filtered = append(filtered, mk)
				}
			}
			if len(filtered) > 0 {
				resolvedShow = filtered
				isCustomized = true
			}
		}
		for mk, mv := range ov.Metrics {
			if allowed, ok := metricAllowed[mk]; ok {
				if mv == "default" {
					delete(explicitMetrics, mk)
					isCustomized = true
				} else if slices.Contains(allowed, mv) {
					explicitMetrics[mk] = mv
					isCustomized = true
				}
			}
		}
	}

	if prefs != nil {
		// 2. Cookie layer
		if cp, ok := prefs.Cookie.Widgets[spec.WidgetKey]; ok {
			applyOverride(cp)
		}
		// 3. Global URL query layer
		if prefs.GlobalDisplay != "" && slices.Contains(spec.AllowedModes, prefs.GlobalDisplay) {
			resolvedDisplay = prefs.GlobalDisplay
			isCustomized = true
			isPreview = true
		}
		if prefs.GlobalHistory != "" && spec.SupportsHistory {
			resolvedHistory = prefs.GlobalHistory
			isCustomized = true
			isPreview = true
		}
		// 4. Widget-specific URL query layer
		if qp, ok := prefs.QueryWidgets[spec.WidgetKey]; ok {
			applyOverride(qp)
			isPreview = true
		}
	}

	// Resolve effective mode for each metric
	metricModes := make(map[string]string, len(allMetricKeys))
	for _, ms := range spec.MetricSpecs {
		if ov, ok := explicitMetrics[ms.Key]; ok {
			metricModes[ms.Key] = ov
			continue
		}
		// Inherit widget-level display if valid for this metric; otherwise fall back to bar
		if resolvedDisplay != "default" && slices.Contains(ms.AllowedModes, resolvedDisplay) {
			metricModes[ms.Key] = resolvedDisplay
		} else if len(ms.AllowedModes) > 0 {
			metricModes[ms.Key] = ms.AllowedModes[0]
		} else {
			metricModes[ms.Key] = "bar"
		}
	}

	// Determine whether widget should render its custom per-metric flow vs default hybrid layout
	showDiffers := len(resolvedShow) != len(allMetricKeys)
	if !showDiffers {
		for i := range allMetricKeys {
			if resolvedShow[i] != allMetricKeys[i] {
				showDiffers = true
				break
			}
		}
	}
	useCustomFlow := resolvedDisplay != "default" || len(explicitMetrics) > 0 || showDiffers

	// Build customize UI payload JSON
	payload := labCustomizePayload{
		ID:         spec.WidgetID,
		Key:        spec.WidgetKey,
		Title:      spec.Title,
		Mode:       resolvedDisplay,
		Modes:      spec.AllowedModes,
		Customized: isCustomized,
		Preview:    isPreview,
	}
	if spec.SupportsHistory {
		payload.History = resolvedHistory
		payload.Histories = labHistoryWindows
	}
	if len(spec.MetricSpecs) > 0 {
		payload.Metrics = make([]labCustomizeMetricJSON, 0, len(spec.MetricSpecs))
		for _, ms := range spec.MetricSpecs {
			payload.Metrics = append(payload.Metrics, labCustomizeMetricJSON{
				Key:     ms.Key,
				Label:   ms.Label,
				Icon:    ms.Icon,
				Visible: slices.Contains(resolvedShow, ms.Key),
				Mode:    explicitMetrics[ms.Key], // empty string means "inherit widget mode"
				Allowed: ms.AllowedModes,
			})
		}
	}
	rawJSON, _ := json.Marshal(payload)

	return labResolvedView{
		Display:        resolvedDisplay,
		History:        resolvedHistory,
		HistoryDur:     labHistoryDuration(resolvedHistory),
		Show:           resolvedShow,
		MetricModes:    metricModes,
		ExplicitMetric: explicitMetrics,
		UseCustomFlow:  useCustomFlow,
		IsCustomized:   isCustomized,
		CustomizeJSON:  string(rawJSON),
	}
}

// ============================================================================
// Rolling Time-Series Ring Buffer & Window Slicing
// ============================================================================

type labTimedSample struct {
	Time  int64
	Value float64
}

type labMetricRing struct {
	samples []labTimedSample
}

func (r *labMetricRing) Push(ts int64, val float64) {
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return
	}
	if n := len(r.samples); n > 0 && r.samples[n-1].Time >= ts {
		r.samples[n-1].Value = val
		return
	}
	r.samples = append(r.samples, labTimedSample{Time: ts, Value: val})
	// Trim entries older than 65 minutes or exceeding 900 samples
	cutoff := ts - 3900
	drop := 0
	for drop < len(r.samples)-2 && r.samples[drop].Time < cutoff {
		drop++
	}
	if len(r.samples)-drop > 900 {
		drop = len(r.samples) - 900
	}
	if drop > 0 {
		r.samples = append([]labTimedSample(nil), r.samples[drop:]...)
	}
}

func (r *labMetricRing) Snapshot() []labTimedSample {
	if len(r.samples) == 0 {
		return nil
	}
	out := make([]labTimedSample, len(r.samples))
	copy(out, r.samples)
	return out
}

// sliceLabSamples extracts values within the requested trailing duration and computes
// min, max (peak), and a human-readable Chinese span label.
func sliceLabSamples(samples []labTimedSample, window time.Duration) (vals []float64, minVal float64, maxVal float64, spanLabel string) {
	if len(samples) == 0 {
		return nil, 0, 0, formatWindowLabelCN(window)
	}
	lastTime := samples[len(samples)-1].Time
	winSec := int64(window.Seconds())
	if winSec <= 0 {
		winSec = 3600
	}
	cutoff := lastTime - winSec

	startIdx := 0
	for startIdx < len(samples) && samples[startIdx].Time < cutoff {
		startIdx++
	}
	if startIdx >= len(samples) {
		startIdx = len(samples) - 1
	}
	sliced := samples[startIdx:]
	vals = make([]float64, len(sliced))
	minVal = sliced[0].Value
	maxVal = sliced[0].Value
	for i, s := range sliced {
		vals[i] = s.Value
		if s.Value < minVal {
			minVal = s.Value
		}
		if s.Value > maxVal {
			maxVal = s.Value
		}
	}

	actualSpan := lastTime - sliced[0].Time
	spanLabel = formatWindowLabelCN(window)
	if actualSpan > 0 && actualSpan+180 < winSec {
		mins := int(math.Max(1, math.Round(float64(actualSpan)/60.0)))
		spanLabel = fmt.Sprintf("最近 %d 分钟", mins)
	} else if actualSpan <= 0 && len(sliced) <= 2 {
		spanLabel = "实时采样"
	}
	return vals, minVal, maxVal, spanLabel
}

func formatWindowLabelCN(window time.Duration) string {
	mins := int(math.Round(window.Minutes()))
	if mins >= 60 {
		return "最近 1 小时"
	}
	if mins <= 0 {
		return "最近 1 小时"
	}
	return fmt.Sprintf("最近 %d 分钟", mins)
}

// ============================================================================
// Server-Side 240° Precision Arc Gauge Builder
// ============================================================================

type labGauge struct {
	TrackPath string
	FilledLen string
	ArcLen    string
	FillLevel string // "neutral", "accent", "warn", "alert"
	IsEmpty   bool
	HasTick   bool
	TickX1    string
	TickY1    string
	TickX2    string
	TickY2    string
	TickTitle string
	Pct       float64
}

func buildLabGauge(pct float64, fillLevel string, hasTick bool, tickPct float64, tickTitle string) labGauge {
	const (
		cx       = 50.0
		cy       = 50.0
		r        = 38.0
		startDeg = 135.0
		sweepDeg = 270.0
	)
	pct = clampPct(pct)
	startRad := startDeg * math.Pi / 180.0
	endRad := (startDeg + sweepDeg) * math.Pi / 180.0
	x1 := cx + r*math.Cos(startRad)
	y1 := cy + r*math.Sin(startRad)
	x2 := cx + r*math.Cos(endRad)
	y2 := cy + r*math.Sin(endRad)

	arcLen := 2.0 * math.Pi * r * (sweepDeg / 360.0)
	filled := (pct / 100.0) * arcLen
	if pct > 0 && filled < 2.0 {
		filled = 2.0
	}

	g := labGauge{
		TrackPath: fmt.Sprintf("M%.1f,%.1f A%.1f,%.1f 0 1,1 %.1f,%.1f", x1, y1, r, r, x2, y2),
		FilledLen: fmt.Sprintf("%.2f", filled),
		ArcLen:    fmt.Sprintf("%.2f", arcLen+40.0),
		FillLevel: fillLevel,
		IsEmpty:   pct <= 0,
		Pct:       pct,
		TickTitle: tickTitle,
	}

	if hasTick && tickPct > 0 && tickPct < 100 {
		tickRad := (startDeg + (tickPct/100.0)*sweepDeg) * math.Pi / 180.0
		tx1 := cx + (r-5.5)*math.Cos(tickRad)
		ty1 := cy + (r-5.5)*math.Sin(tickRad)
		tx2 := cx + (r+5.5)*math.Cos(tickRad)
		ty2 := cy + (r+5.5)*math.Sin(tickRad)
		g.HasTick = true
		g.TickX1 = fmt.Sprintf("%.1f", tx1)
		g.TickY1 = fmt.Sprintf("%.1f", ty1)
		g.TickX2 = fmt.Sprintf("%.1f", tx2)
		g.TickY2 = fmt.Sprintf("%.1f", ty2)
	}
	return g
}

// ============================================================================
// Shared Metric Item & Adaptive Grid Flow Layout
// ============================================================================

type labMetricItem struct {
	Key          string
	PartID       string
	Label        string
	ShortLabel   string
	Icon         string
	Mode         string // "bar", "graph", "text", "gauge", "heatmap"
	IsBtop       bool
	FullWidth    bool
	ValueText    string
	UnitText     string
	BarValueText string
	SubText      string
	Pct          float64
	FillLevel    string // "neutral", "accent", "warn", "alert"
	HasTick      bool
	TickPct      float64
	TickTitle    string
	Spark        labSparkline
	Gauge        labGauge
	Cores        []labCoreBar
	CoreSummary  string
	HistorySpan  string
	Tooltip      string
}

func (m labMetricItem) PartKey() string {
	if m.PartID != "" {
		return m.PartID
	}
	if m.Key != "" {
		return "m-" + m.Key
	}
	return "m-item"
}

// layoutLabMetricFlow marks items as FullWidth so a 2-column CSS grid never has
// awkward orphan half-width cards. It also enables btop segmented bars for hardware metrics.
func layoutLabMetricFlow(items []labMetricItem) []labMetricItem {
	for idx := range items {
		if items[idx].PartID == "" {
			items[idx].PartID = fmt.Sprintf("mi-%d-%s", idx, items[idx].Key)
		}
		if !strings.HasPrefix(items[idx].Key, "usage.") {
			items[idx].IsBtop = true
		}
	}
	isAlwaysFull := func(it labMetricItem) bool {
		if it.Mode == "bar" || it.Mode == "heatmap" {
			return true
		}
		if it.Key == "cores" && (it.Mode == "bar" || it.Mode == "heatmap") {
			return true
		}
		return false
	}

	i := 0
	for i < len(items) {
		if isAlwaysFull(items[i]) {
			items[i].FullWidth = true
			i++
			continue
		}
		// Find contiguous run of card-style items (graph / gauge / text)
		start := i
		for i < len(items) && !isAlwaysFull(items[i]) {
			items[i].FullWidth = false
			i++
		}
		runLen := i - start
		if runLen%2 == 1 {
			// Stretch the final solo card across both columns for visual balance
			items[i-1].FullWidth = true
		}
	}
	return items
}

func labCoreHeatLevel(usage float64) int {
	switch {
	case usage >= 90:
		return 5
	case usage >= 70:
		return 4
	case usage >= 45:
		return 3
	case usage >= 20:
		return 2
	case usage >= 5:
		return 1
	default:
		return 0
	}
}

// executeTemplateIsolated executes a template into a local bytes.Buffer instead of
// widgetBase.templateBuffer so per-request server-side rendering is completely race-free.
func executeTemplateIsolated(t *template.Template, data any) template.HTML {
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return template.HTML(fmt.Sprintf(`<div class="lab-empty-state lab-empty-alert">渲染错误: %s</div>`, template.HTMLEscapeString(err.Error())))
	}
	return template.HTML(buf.String())
}

// labViewHeader carries the header metadata that widget-base.html queries.
type labViewHeader struct {
	*widgetBase
	HeaderIcon    template.HTML
	WidgetKey     string
	Summary       template.HTML
	CustomizeJSON string
	Customized    bool
}

func (h labViewHeader) LabHeaderIcon() template.HTML {
	return h.HeaderIcon
}

func (h labViewHeader) LabWidgetKey() string {
	return h.WidgetKey
}

func (h labViewHeader) LabLayoutKey() string {
	if h.widgetBase != nil && h.widgetBase.layoutKey != "" {
		return h.widgetBase.layoutKey
	}
	if h.WidgetKey != "" {
		return h.WidgetKey
	}
	if h.widgetBase != nil {
		return h.widgetBase.LabLayoutKey()
	}
	return ""
}

func (h labViewHeader) LabSummary() template.HTML {
	return h.Summary
}

func (h labViewHeader) LabCustomizeJSON() string {
	return h.CustomizeJSON
}

func (h labViewHeader) LabIsCustomized() bool {
	return h.Customized
}

func labSummarySpan(cls, text string) string {
	esc := template.HTMLEscapeString(text)
	if cls == "" {
		return esc
	}
	return `<span class="` + template.HTMLEscapeString(cls) + `">` + esc + `</span>`
}
