package glance

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

const (
	defaultLabTrainingSmoothing = 0.6
	labTrainingChartWidth       = 600.0
	labTrainingChartHeight      = 220.0
	labTrainingPadTop           = 12.0
	labTrainingPadBot           = 12.0
)

var labTrainingTemplate = mustParseTemplate("lab-training.html", "widget-base.html", "lab-partials.html")

type labTrainingRef struct {
	Source string `yaml:"source" json:"source"`
	Run    string `yaml:"run" json:"run"`
	Tag    string `yaml:"tag" json:"tag"`
}

type labTrainingSeriesConfig struct {
	labTrainingRef `yaml:",inline"`
	Smoothing      *float64 `yaml:"smoothing"`
}

type labTrainingRun struct {
	Source, Type, SourceLabel, Run string
	Tags                           []string
	Stale                          bool
	UpdatedAt                      int64
	Option                         string
}

type labTrainingRunKey struct{ Source, Run string }

type labTrainingYTick struct {
	Label    string
	TopPct   float64
	SVG_Y    float64
	Baseline bool
}

type labTrainingXTick struct {
	Label    string
	LeftPct  float64
	SVG_X    float64
	Align    string
	Gridline bool
}

type labTrainingSeriesData struct {
	Available bool
	Stale     bool
	Count     int64
	Steps     []int64
	Values    []float64
}

type labTrainingCachedSeries struct {
	Data    labTrainingSeriesData
	Curves  map[float64]labTrainingCurve
	Expires time.Time
}

type labTrainingCurve struct {
	Available      bool
	Stale          bool
	Tag            string
	Count          int64
	FirstStep      int64
	LastStep       int64
	Smoothing      float64
	SmoothingText  string
	RawLastText    string
	SmoothLastText string
	RangeText      string
	RawPath        string
	SmoothPath     string
	AreaPath       string
	YTicks         []labTrainingYTick
	XTicks         []labTrainingXTick
	SinglePoint    bool
	LastXPct       float64
	LastRawYPct    float64
	LastSmoothYPct float64
}

type labTrainingWidget struct {
	widgetBase     `yaml:",inline"`
	labTrainingRef `yaml:",inline"`
	Key            string                    `yaml:"id"`
	CollectorURL   string                    `yaml:"collector-url"`
	Smoothing      *float64                  `yaml:"smoothing"`
	Series         []labTrainingSeriesConfig `yaml:"series"`

	available bool
	stale     bool
	runs      []labTrainingRun
	byRun     map[labTrainingRunKey]int
	curves    map[labTrainingRef]labTrainingCachedSeries
}

func (w *labTrainingWidget) defaultLabKey() string { return "training" }
func (w *labTrainingWidget) getLabKey() string     { return w.Key }
func (w *labTrainingWidget) setLabKey(k string)    { w.Key = k }

func (w *labTrainingWidget) initialize() error {
	w.withTitle("训练曲线").withCacheDuration(10 * time.Second)
	if w.CollectorURL == "" {
		w.CollectorURL = labCollectorBaseURL
	}
	if len(w.Series) == 0 {
		w.Series = []labTrainingSeriesConfig{{labTrainingRef: w.labTrainingRef}}
	}
	w.curves = make(map[labTrainingRef]labTrainingCachedSeries)
	return nil
}

func resolveTrainingSmoothing(slotOverride, widgetOverride *float64) float64 {
	val := defaultLabTrainingSmoothing
	if widgetOverride != nil {
		val = *widgetOverride
	}
	if slotOverride != nil {
		val = *slotOverride
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return defaultLabTrainingSmoothing
	}
	if val < 0 {
		return 0
	}
	if val > 0.99 {
		return 0.99
	}
	return val
}

func labTrainingSourceLabel(source, runType string) string {
	if strings.EqualFold(runType, "wandb") || strings.EqualFold(source, "wandb") {
		if source == "" || strings.EqualFold(source, "wandb") {
			return "W&B"
		}
		return "W&B·" + source
	}
	return source
}

func (w *labTrainingWidget) update(ctx context.Context) {
	defer func() { w.withError(nil).scheduleNextUpdate() }()
	endpoint := strings.TrimRight(w.CollectorURL, "/") + "/api/training/runs"
	raw, _, err := fetchLabCollectorJSON(ctx, endpoint, 1800*time.Millisecond)
	if err != nil {
		w.stale = w.available
		return
	}
	w.available, w.stale = raw.Get("available").Bool(), raw.Get("stale").Bool()

	sources := make(map[string]bool)
	sourceTypes := make(map[string]string)
	for _, source := range raw.Get("sources").Array() {
		name := source.Get("name").String()
		sources[name] = source.Get("stale").Bool() || source.Get("available").Type == gjson.False
		if typ := strings.TrimSpace(source.Get("type").String()); typ != "" {
			sourceTypes[name] = typ
		}
	}
	w.runs = nil
	for _, item := range raw.Get("runs").Array() {
		source := item.Get("source").String()
		runType := strings.TrimSpace(item.Get("type").String())
		if runType == "" {
			runType = sourceTypes[source]
		}
		run := labTrainingRun{
			Source:      source,
			Type:        runType,
			SourceLabel: labTrainingSourceLabel(source, runType),
			Run:         item.Get("run").String(),
			UpdatedAt:   item.Get("updated_at").Int(),
		}
		for _, tag := range item.Get("tags").Array() {
			run.Tags = append(run.Tags, tag.String())
		}
		if run.Source == "" || run.Run == "" || len(run.Tags) == 0 {
			continue
		}
		run.Stale = sources[run.Source]
		value, _ := json.Marshal(labTrainingRef{Source: run.Source, Run: run.Run})
		run.Option = string(value)
		w.runs = append(w.runs, run)
	}
	slices.SortStableFunc(w.runs, func(a, b labTrainingRun) int {
		switch {
		case a.UpdatedAt > b.UpdatedAt:
			return -1
		case a.UpdatedAt < b.UpdatedAt:
			return 1
		}
		return strings.Compare(a.Source+"/"+a.Run, b.Source+"/"+b.Run)
	})
	w.byRun = make(map[labTrainingRunKey]int, len(w.runs))
	for i, run := range w.runs {
		w.byRun[labTrainingRunKey{run.Source, run.Run}] = i
	}
}

func (w *labTrainingWidget) pick(ref labTrainingRef, preference bool) (labTrainingRef, *labTrainingRun) {
	if ref.Source != "" && ref.Run != "" {
		if i, ok := w.byRun[labTrainingRunKey{ref.Source, ref.Run}]; ok {
			return resolveLabTrainingTag(ref, &w.runs[i], preference)
		}
		return ref, nil
	}
	for i := range w.runs {
		run := &w.runs[i]
		sourceMatch := ref.Source == "" || ref.Source == run.Source || (run.Type != "" && strings.EqualFold(ref.Source, run.Type))
		if sourceMatch && (ref.Run == "" || ref.Run == run.Run) &&
			(ref.Tag == "" || slices.Contains(run.Tags, ref.Tag)) {
			return resolveLabTrainingTag(ref, run, false)
		}
	}
	return ref, nil
}

func resolveLabTrainingTag(ref labTrainingRef, run *labTrainingRun, preference bool) (labTrainingRef, *labTrainingRun) {
	ref.Source, ref.Run = run.Source, run.Run
	if slices.Contains(run.Tags, ref.Tag) {
		return ref, run
	}
	if ref.Tag != "" && !preference {
		return ref, run
	}
	ref.Tag = run.Tags[0]
	for _, candidate := range []string{"train/loss", "loss", "train_loss", "val/loss"} {
		if slices.Contains(run.Tags, candidate) {
			ref.Tag = candidate
			break
		}
	}
	return ref, run
}

func (w *labTrainingWidget) fetchSeries(ctx context.Context, ref labTrainingRef) (labTrainingSeriesData, error) {
	query := url.Values{"source": {ref.Source}, "run": {ref.Run}, "tag": {ref.Tag}, "max_points": {"500"}}
	endpoint := strings.TrimRight(w.CollectorURL, "/") + "/api/training/series?" + query.Encode()
	raw, _, err := fetchLabCollectorJSON(ctx, endpoint, 1400*time.Millisecond)
	if err != nil {
		return labTrainingSeriesData{}, err
	}
	return readLabTrainingSeries(raw), nil
}

func readLabTrainingSeries(raw gjson.Result) labTrainingSeriesData {
	points := raw.Get("points").Array()
	values := make([]float64, 0, len(points))
	steps := make([]int64, 0, len(points))
	for _, point := range points {
		v, step := point.Get("value"), point.Get("step")
		if v.Type != gjson.Number || step.Type != gjson.Number || math.IsNaN(v.Float()) || math.IsInf(v.Float(), 0) {
			continue
		}
		values = append(values, v.Float())
		steps = append(steps, step.Int())
	}
	if len(values) == 0 {
		return labTrainingSeriesData{}
	}
	return labTrainingSeriesData{
		Available: true,
		Count:     max(int64(len(values)), raw.Get("point_count").Int()),
		Steps:     steps,
		Values:    values,
	}
}

func computeLabTrainingEMA(values []float64, weight float64) []float64 {
	out := make([]float64, len(values))
	if weight <= 0 || len(values) <= 1 {
		copy(out, values)
		return out
	}
	var last float64
	for i, v := range values {
		last = last*weight + (1.0-weight)*v
		debias := 1.0 - math.Pow(weight, float64(i+1))
		if debias > 0 {
			out[i] = last / debias
		} else {
			out[i] = v
		}
	}
	return out
}

func niceTrainingYTicks(minV, maxV float64) (yLow, yHigh float64, ticks []float64) {
	if minV == maxV {
		pad := max(math.Abs(minV)*0.05, 0.001)
		minV -= pad
		maxV += pad
	}
	span := maxV - minV
	if span <= 0 {
		span = 1.0
	}
	exp := math.Floor(math.Log10(span / 4.0))
	var candidates []float64
	for p := int(exp) - 1; p <= int(exp)+1; p++ {
		base := math.Pow(10, float64(p))
		for _, factor := range []float64{1.0, 2.0, 2.5, 5.0} {
			candidates = append(candidates, factor*base)
		}
	}
	bestScore := math.Inf(-1)
	bestStep := span / 4.0
	bestLo, bestHi, bestCount := minV, maxV, 4
	found := false
	for _, step := range candidates {
		if step <= 0 {
			continue
		}
		lo := math.Floor(minV/step+1e-9) * step
		hi := math.Ceil(maxV/step-1e-9) * step
		intervals := int(math.Round((hi - lo) / step))
		if intervals >= 3 && intervals <= 6 {
			util := span / (hi - lo)
			score := util - 0.05*math.Abs(float64(intervals-4))
			if !found || score > bestScore {
				found = true
				bestScore = score
				bestStep = step
				bestLo, bestHi, bestCount = lo, hi, intervals
			}
		}
	}
	ticks = make([]float64, 0, bestCount+1)
	for i := 0; i <= bestCount; i++ {
		val := bestLo + float64(i)*bestStep
		if math.Abs(val) < bestStep*1e-9 {
			val = 0
		}
		ticks = append(ticks, val)
	}
	return bestLo, bestHi, ticks
}

func formatTrainingStepLabel(step int64) string {
	absStep := step
	if absStep < 0 {
		absStep = -absStep
	}
	if absStep >= 1000000 && absStep%100000 == 0 {
		return strconv.FormatFloat(float64(step)/1000000.0, 'g', 4, 64) + "M"
	}
	if absStep >= 1000 && absStep%100 == 0 {
		return strconv.FormatFloat(float64(step)/1000.0, 'g', 4, 64) + "k"
	}
	return strconv.FormatInt(step, 10)
}

func formatTrainingAxisValue(v float64) string {
	if math.Abs(v) < 1e-12 {
		return "0"
	}
	av := math.Abs(v)
	if av >= 1e6 && math.Mod(av, 1e5) < 1 {
		return strconv.FormatFloat(v/1e6, 'g', 4, 64) + "M"
	}
	if av >= 1e4 && math.Mod(av, 100) < 1 {
		return strconv.FormatFloat(v/1e3, 'g', 4, 64) + "k"
	}
	return strconv.FormatFloat(v, 'g', 4, 64)
}

func formatTrainingScalar(v float64) string {
	if math.Abs(v) < 1e-12 {
		return "0"
	}
	return fmt.Sprintf("%.4g", v)
}

func niceTrainingStepTicks(first, last int64, width float64) []labTrainingXTick {
	if first == last {
		return []labTrainingXTick{{
			Label:   formatTrainingStepLabel(last),
			LeftPct: 50.0,
			SVG_X:   width * 0.5,
			Align:   "center",
		}}
	}
	span := float64(last - first)
	exp := math.Floor(math.Log10(max(span/4.0, 1.0)))
	var candidates []int64
	for p := int(exp) - 1; p <= int(exp)+1; p++ {
		base := math.Pow(10, float64(max(0, p)))
		for _, factor := range []float64{1.0, 2.0, 2.5, 5.0} {
			s := int64(math.Round(factor * base))
			if s >= 1 && !slices.Contains(candidates, s) {
				candidates = append(candidates, s)
			}
		}
	}
	slices.Sort(candidates)
	step := max(int64(1), (last-first)/4)
	bestScore := math.Inf(-1)
	found := false
	for _, s := range candidates {
		lo := ((first + s - 1) / s) * s
		if first <= 0 {
			lo = (first / s) * s
		}
		hi := (last / s) * s
		if hi < lo {
			continue
		}
		cnt := int((hi-lo)/s) + 1
		if cnt >= 2 && cnt <= 6 {
			score := -math.Abs(float64(cnt - 4))
			if !found || score > bestScore {
				found = true
				bestScore = score
				step = s
			}
		}
	}

	ticks := []labTrainingXTick{{
		Label:   formatTrainingStepLabel(first),
		LeftPct: 0,
		SVG_X:   0,
		Align:   "start",
	}}
	k := ((first + step - 1) / step) * step
	if first <= 0 {
		k = (first / step) * step
	}
	for k < last {
		pos := (float64(k) - float64(first)) / span
		pct := pos * 100.0
		if pct >= 14.0 && pct <= 86.0 {
			ticks = append(ticks, labTrainingXTick{
				Label:    formatTrainingStepLabel(k),
				LeftPct:  pct,
				SVG_X:    pos * width,
				Align:    "center",
				Gridline: true,
			})
		}
		k += step
	}
	ticks = append(ticks, labTrainingXTick{
		Label:   formatTrainingStepLabel(last),
		LeftPct: 100.0,
		SVG_X:   width,
		Align:   "end",
	})
	return ticks
}

func buildLabTrainingCurve(tag string, data labTrainingSeriesData, smoothing float64) labTrainingCurve {
	n := len(data.Values)
	if !data.Available || n == 0 {
		return labTrainingCurve{Stale: data.Stale}
	}

	smooth := computeLabTrainingEMA(data.Values, smoothing)
	minV, maxV := data.Values[0], data.Values[0]
	for i, v := range data.Values {
		minV = min(minV, v, smooth[i])
		maxV = max(maxV, v, smooth[i])
	}
	yLow, yHigh, tickVals := niceTrainingYTicks(minV, maxV)
	usableH := labTrainingChartHeight - labTrainingPadTop - labTrainingPadBot
	valToY := func(v float64) float64 {
		norm := (v - yLow) / (yHigh - yLow)
		if norm < 0 {
			norm = 0
		}
		if norm > 1 {
			norm = 1
		}
		return labTrainingPadTop + (1.0-norm)*usableH
	}

	yTicks := make([]labTrainingYTick, 0, len(tickVals))
	for i, tv := range tickVals {
		y := valToY(tv)
		yTicks = append(yTicks, labTrainingYTick{
			Label:    formatTrainingAxisValue(tv),
			TopPct:   (y / labTrainingChartHeight) * 100.0,
			SVG_Y:    y,
			Baseline: i == 0,
		})
	}

	first, last := data.Steps[0], data.Steps[n-1]
	xTicks := niceTrainingStepTicks(first, last, labTrainingChartWidth)

	rangeText := formatTrainingScalar(minV)
	if minV != maxV {
		rangeText = fmt.Sprintf("%s–%s", formatTrainingScalar(minV), formatTrainingScalar(maxV))
	}

	curve := labTrainingCurve{
		Available:      true,
		Stale:          data.Stale,
		Tag:            tag,
		Count:          data.Count,
		FirstStep:      first,
		LastStep:       last,
		Smoothing:      smoothing,
		SmoothingText:  fmt.Sprintf("%.2g", smoothing),
		RawLastText:    formatTrainingScalar(data.Values[n-1]),
		SmoothLastText: formatTrainingScalar(smooth[n-1]),
		RangeText:      rangeText,
		YTicks:         yTicks,
		XTicks:         xTicks,
	}

	if n == 1 {
		y := valToY(data.Values[0])
		yPct := (y / labTrainingChartHeight) * 100.0
		curve.SinglePoint = true
		curve.LastXPct = 50.0
		curve.LastRawYPct = yPct
		curve.LastSmoothYPct = yPct
		return curve
	}

	span := float64(last - first)
	var rawBuf, smoothBuf strings.Builder
	var firstX, lastX, lastRawY, lastSmoothY float64
	for i := 0; i < n; i++ {
		pos := float64(i) / float64(n-1)
		if span > 0 {
			pos = (float64(data.Steps[i]) - float64(first)) / span
		}
		x := pos * labTrainingChartWidth
		ry := valToY(data.Values[i])
		sy := valToY(smooth[i])
		if i == 0 {
			firstX = x
			fmt.Fprintf(&rawBuf, "M%.1f,%.1f", x, ry)
			fmt.Fprintf(&smoothBuf, "M%.1f,%.1f", x, sy)
		} else {
			fmt.Fprintf(&rawBuf, " L%.1f,%.1f", x, ry)
			fmt.Fprintf(&smoothBuf, " L%.1f,%.1f", x, sy)
		}
		lastX, lastRawY, lastSmoothY = x, ry, sy
	}

	baselineY := valToY(yLow)
	curve.RawPath = rawBuf.String()
	curve.SmoothPath = smoothBuf.String()
	curve.AreaPath = fmt.Sprintf("%s L%.1f,%.1f L%.1f,%.1f Z", curve.SmoothPath, lastX, baselineY, firstX, baselineY)
	curve.LastXPct = (lastX / labTrainingChartWidth) * 100.0
	curve.LastRawYPct = (lastRawY / labTrainingChartHeight) * 100.0
	curve.LastSmoothYPct = (lastSmoothY / labTrainingChartHeight) * 100.0
	return curve
}

type labTrainingSlot struct {
	Ref          labTrainingRef
	Run          *labTrainingRun
	TagAvailable bool
	Smoothing    float64
	Curve        labTrainingCurve
}

func (w *labTrainingWidget) fillCurves(ctx context.Context, slots []labTrainingSlot) {
	ctx, cancel := context.WithTimeout(ctx, 1600*time.Millisecond)
	defer cancel()
	now := time.Now()
	pending := make(map[labTrainingRef]*labTrainingCachedSeries)
	var wg sync.WaitGroup
	workers := make(chan struct{}, 4)
	for _, slot := range slots {
		ref := slot.Ref
		if !slot.TagAvailable {
			continue
		}
		prior := w.curves[ref]
		if now.Before(prior.Expires) || pending[ref] != nil {
			continue
		}
		result := new(labTrainingCachedSeries)
		pending[ref] = result
		wg.Go(func() {
			select {
			case workers <- struct{}{}:
				defer func() { <-workers }()
			case <-ctx.Done():
				*result = prior
				result.Data.Stale = true
				result.Expires = now.Add(3 * time.Second)
				return
			}
			series, err := w.fetchSeries(ctx, ref)
			if err != nil {
				series = prior.Data
				series.Stale = true
				*result = labTrainingCachedSeries{Data: series, Expires: now.Add(3 * time.Second)}
			} else {
				*result = labTrainingCachedSeries{Data: series, Expires: now.Add(10 * time.Second)}
			}
		})
	}
	wg.Wait()
	for ref, result := range pending {
		w.curves[ref] = *result
	}
	for i := range slots {
		if slots[i].Run != nil && slots[i].TagAvailable {
			entry := w.curves[slots[i].Ref]
			if entry.Curves == nil {
				entry.Curves = make(map[float64]labTrainingCurve, 2)
			}
			curve, ok := entry.Curves[slots[i].Smoothing]
			if !ok {
				curve = buildLabTrainingCurve(slots[i].Ref.Tag, entry.Data, slots[i].Smoothing)
				entry.Curves[slots[i].Smoothing] = curve
				w.curves[slots[i].Ref] = entry
			}
			slots[i].Curve = curve
		}
	}
	for len(w.curves) > max(64, len(slots)) {
		var oldest labTrainingRef
		var earliest time.Time
		for ref, candidate := range w.curves {
			if earliest.IsZero() || candidate.Expires.Before(earliest) {
				oldest, earliest = ref, candidate.Expires
			}
		}
		delete(w.curves, oldest)
	}
}

func buildTrainingSummary(available bool, slots []labTrainingSlot) template.HTML {
	if !available {
		return template.HTML(labSummarySpan("lab-text-alert", "暂不可用"))
	}
	for _, s := range slots {
		if s.Curve.Available {
			return template.HTML(fmt.Sprintf("%s %s", template.HTMLEscapeString(s.Curve.Tag), template.HTMLEscapeString(s.Curve.RawLastText)))
		}
	}
	return "暂无曲线"
}

func (w *labTrainingWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
	ctx := context.Background()
	var preferences map[int]labTrainingRef
	if prefs != nil {
		if prefs.Context != nil {
			ctx = prefs.Context
		}
		preferences = prefs.Cookie.Widgets[w.Key].Training
	}
	slots := make([]labTrainingSlot, len(w.Series))
	for i, configured := range w.Series {
		ref, run := w.pick(configured.labTrainingRef, false)
		if preferred, ok := preferences[i]; ok && preferred.Source != "" && preferred.Run != "" {
			if selection, selectedRun := w.pick(preferred, true); selectedRun != nil {
				ref, run = selection, selectedRun
			}
		}
		slots[i] = labTrainingSlot{
			Ref:          ref,
			Run:          run,
			TagAvailable: run != nil && slices.Contains(run.Tags, ref.Tag),
			Smoothing:    resolveTrainingSmoothing(configured.Smoothing, w.Smoothing),
		}
	}
	w.fillCurves(ctx, slots)
	return executeTemplateIsolated(labTrainingTemplate, struct {
		labViewHeader
		Available, Stale bool
		Slots            []labTrainingSlot
		Runs             []labTrainingRun
	}{
		labViewHeader: labViewHeader{
			widgetBase: &w.widgetBase, HeaderIcon: renderLabIcon("chart-line", "lab-icon-title"), WidgetKey: w.Key, Summary: buildTrainingSummary(w.available, slots),
		},
		Available: w.available, Stale: w.stale, Slots: slots, Runs: w.runs,
	})
}

func (w *labTrainingWidget) Render() template.HTML { return w.RenderWithPrefs(nil) }
