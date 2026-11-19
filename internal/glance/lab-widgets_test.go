package glance

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLabIconsEmbeddedAndNormalized(t *testing.T) {
	required := []string{
		"gpu", "memory-stick", "zap", "thermometer", "audio-waveform",
		"cpu", "hard-drive", "gauge", "grid-3x3", "activity",
		"bot", "coins", "square-terminal", "terminal", "flask-conical",
		"trending-up", "layout-dashboard", "layout-grid", "sliders-horizontal",
		"chart-area", "chart-column", "circle-gauge", "type", "list", "rows-3",
		"rotate-ccw", "clock", "timer", "hourglass", "database", "file-text",
		"chevron-down", "arrow-up", "arrow-down", "arrow-left", "arrow-right",
		"ellipsis-vertical", "grip-vertical", "eye", "eye-off",
		"brand-claude", "brand-codex", "brand-agy",
	}
	for _, name := range required {
		svg := string(renderLabIcon(name, "lab-icon-sm"))
		if !strings.HasPrefix(svg, `<svg class="lab-icon lab-icon-sm"`) {
			t.Fatalf("icon %q missing normalized svg header: %s", name, svg)
		}
		if !strings.Contains(svg, `stroke="currentColor"`) {
			t.Fatalf("icon %q missing currentColor stroke", name)
		}
		if !strings.HasSuffix(svg, `</svg>`) {
			t.Fatalf("icon %q missing closing tag", name)
		}
	}

	// Alias resolution
	if got := string(renderLabIcon("vram")); !strings.Contains(got, "<rect") {
		t.Fatalf("vram alias did not resolve to memory-stick: %s", got)
	}
	if got := labAgentIconName("claude"); got != "brand-claude" {
		t.Fatalf("expected brand-claude, got %q", got)
	}
	if got := labAgentIconName("codex"); got != "brand-codex" {
		t.Fatalf("expected brand-codex, got %q", got)
	}
	if got := labAgentIconName("agy"); got != "brand-agy" {
		t.Fatalf("expected brand-agy, got %q", got)
	}
}

func TestLabViewPrefsPrecedenceAndValidation(t *testing.T) {
	cookieJSON := `{"w":{"gpu":{"d":"bar","h":"30m","m":{"vram":"gauge","temp":"text"}},"agents":{"d":"compact"}}}`
	req := httptest.NewRequest(http.MethodGet, "/api/pages/lab/content/?gpu.vram=graph&history=15m&gpu.bad=evil&gpu=invalidmode", nil)
	req.AddCookie(&http.Cookie{
		Name:  labPrefsCookieName,
		Value: url.QueryEscape(cookieJSON),
	})

	prefs := parseLabViewPrefs(req)
	spec := labWidgetViewSpec{
		WidgetID:        1,
		WidgetKey:       "gpu",
		Title:           "GPU 遥测",
		AllowedModes:    []string{"default", "bar", "graph", "text", "gauge"},
		DefaultMode:     "default",
		SupportsHistory: true,
		MetricSpecs: []labMetricSpec{
			{Key: "util", Label: "占用", Icon: "activity", AllowedModes: []string{"bar", "graph", "text", "gauge"}},
			{Key: "vram", Label: "显存", Icon: "memory-stick", AllowedModes: []string{"bar", "graph", "text", "gauge"}},
			{Key: "temp", Label: "温度", Icon: "thermometer", AllowedModes: []string{"bar", "graph", "text", "gauge"}},
		},
	}

	resolved := resolveLabWidgetView(spec, prefs)
	if resolved.Display != "bar" {
		t.Fatalf("expected display bar from cookie (ignoring invalid query), got %q", resolved.Display)
	}
	if resolved.History != "15m" {
		t.Fatalf("expected history 15m from query overriding cookie 30m, got %q", resolved.History)
	}
	if resolved.MetricModes["vram"] != "graph" {
		t.Fatalf("expected vram graph from query overriding cookie gauge, got %q", resolved.MetricModes["vram"])
	}
	if resolved.MetricModes["temp"] != "text" {
		t.Fatalf("expected temp text from cookie, got %q", resolved.MetricModes["temp"])
	}
	if resolved.MetricModes["util"] != "bar" {
		t.Fatalf("expected util to inherit widget mode bar, got %q", resolved.MetricModes["util"])
	}
	if !resolved.UseCustomFlow || !resolved.IsCustomized {
		t.Fatalf("expected custom flow and customized=true")
	}

	// Default with no prefs matches default layout
	defResolved := resolveLabWidgetView(spec, nil)
	if defResolved.Display != "default" || defResolved.UseCustomFlow || defResolved.IsCustomized {
		t.Fatalf("expected untouched default layout when no prefs set: %+v", defResolved)
	}
}

func TestLabHistorySlicingAndGauge(t *testing.T) {
	now := int64(1800000000)
	samples := []labTimedSample{
		{Time: now - 3500, Value: 99},
		{Time: now - 1200, Value: 40},
		{Time: now - 600, Value: 60},
		{Time: now - 60, Value: 80},
		{Time: now, Value: 50},
	}

	vals15, minV, maxV, _ := sliceLabSamples(samples, 15*time.Minute)
	if len(vals15) != 3 {
		t.Fatalf("expected 3 samples within 15m, got %d: %v", len(vals15), vals15)
	}
	if minV != 50 || maxV != 80 {
		t.Fatalf("expected min=50 max=80, got %.1f/%.1f", minV, maxV)
	}

	g := buildLabGauge(75, "warn", true, 90, "阈值 7.3G")
	if !g.HasTick || g.TrackPath == "" || g.FilledLen == "" {
		t.Fatalf("invalid gauge geometry: %+v", g)
	}
}

func TestLabMetricFlowLayoutNoOrphans(t *testing.T) {
	items := []labMetricItem{
		{Key: "util", Mode: "graph"},
		{Key: "vram", Mode: "graph"},
		{Key: "power", Mode: "graph"},
		{Key: "temp", Mode: "bar"},
		{Key: "clock", Mode: "text"},
	}
	out := layoutLabMetricFlow(items)
	if out[0].FullWidth || out[1].FullWidth {
		t.Fatalf("first pair of graphs should be half-width")
	}
	if !out[2].FullWidth {
		t.Fatalf("3rd solo graph before bar should be full-width")
	}
	if !out[3].FullWidth {
		t.Fatalf("bar should always be full-width")
	}
	if !out[4].FullWidth {
		t.Fatalf("solo trailing text card should be full-width")
	}
}

func TestLabSectionAndSpanDefaults(t *testing.T) {
	cases := []struct {
		typ     string
		section string
		span    int
	}{
		{"lab-gpu", "hw", 1},
		{"lab-system", "hw", 1},
		{"lab-cpu", "hw", 1},
		{"lab-memory", "hw", 1},
		{"lab-disks", "hw", 1},
		{"lab-agents", "sessions", 1},
		{"lab-usage", "sessions", 1},
		{"lab-tmux", "sessions", 1},
		{"lab-live", "sessions", 1},
		{"lab-services", "portal", 1},
		{"lab-training", "lab", 2},
		{"lab-tensorboard", "lab", 2},
	}
	for _, tc := range cases {
		wb := widgetBase{Type: tc.typ}
		if got := wb.LabSection(); got != tc.section {
			t.Errorf("%s LabSection() = %q, want %q", tc.typ, got, tc.section)
		}
		if got := wb.LabSpan(); got != tc.span {
			t.Errorf("%s LabSpan() = %d, want %d", tc.typ, got, tc.span)
		}
	}

	override := widgetBase{Type: "lab-gpu", Section: "实验", Span: 2}
	if override.LabSection() != "lab" || override.LabSpan() != 2 {
		t.Fatalf("unexpected override: section=%q span=%d", override.LabSection(), override.LabSpan())
	}
	unknown := widgetBase{Type: "lab-gpu", Section: "unknown", Span: 9}
	if unknown.LabSection() != "hw" || unknown.LabSpan() != 1 {
		t.Fatalf("expected fallback to widget type defaults, got section=%q span=%d", unknown.LabSection(), unknown.LabSpan())
	}
}
