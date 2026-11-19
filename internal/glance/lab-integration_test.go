package glance

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"gopkg.in/yaml.v3"
)

func TestLabQuotaIncludesExtraAndFallbackWindows(t *testing.T) {
	raw := gjson.Parse(`{
		"five_hour":{"used_percent":0},
		"windows":[{"label":"Fable only","window_minutes":10080,"used_percent":100,"extra":true}],
		"weekly":{"used_percent":72},
		"reset_credits":{"available":3,"next_expires_at":1796066633},
		"extra_usage":{"used":0,"limit":0,"unit":"Credits"},
		"pace":{"primary":"16% in deficit | Expected 54% used | Projected empty in 1h 10m",
		        "secondary":"6% in reserve | Lasts until reset"}
	}`)
	provider := buildUsageProvider(raw, "Claude Code", "claude")
	if len(provider.Windows) != 3 || provider.Windows[0].Label != "Fable only · 每周" ||
		!provider.Windows[0].Extra || !provider.Windows[1].Available || provider.Windows[1].UsedPct != 0 {
		t.Fatalf("unexpected windows: %+v", provider.Windows)
	}
	if len(provider.Details) != 2 || !strings.Contains(provider.Details[0].Value, "最近到期") ||
		provider.Details[1].Value != "0 / 0 额度" {
		t.Fatalf("unexpected quota details: %+v", provider.Details)
	}
	if len(provider.Pace) != 2 || !provider.Pace[0].Warn || !strings.Contains(provider.Pace[0].Value, "1小时10分") ||
		provider.Pace[1].Summary != "可用至重置" {
		t.Fatalf("unexpected pace: %+v", provider.Pace)
	}
}

func TestLabLiveExpandsConfiguredSources(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/tmux":
			fmt.Fprint(w, `{"available":true,"sessions":[{"session_name":"a/b","attached":0,"pane":{"line_count":3,"tail":["<sample>",""],"progress":{"percent":0,"raw":"0%"}}}]}`)
		case "/api/tmux/a%2Fb/tail":
			if r.URL.Query().Get("lines") != "25" {
				t.Errorf("unexpected line count: %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"tail":["earlier","<sample>",""]}`)
		default:
			t.Errorf("unexpected request path %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	widget := &labLiveWidget{CollectorURL: server.URL, Sessions: []string{"a/b"}, Logs: []string{}, Lines: 1, Expanded: 25}
	widget.initialize()
	widget.update(context.Background())
	html := string(widget.Render())
	for _, expected := range []string{"未连接", "aria-valuenow=\"0.0\"", "earlier", "&lt;sample&gt;"} {
		if !strings.Contains(html, expected) {
			t.Errorf("rendered output missing %q", expected)
		}
	}
	if strings.Contains(html, "<sample>") {
		t.Fatal("terminal output was interpreted as markup")
	}
}

func TestLabTrainingSelectionUsesCatalogueAndStepCoordinates(t *testing.T) {
	requests := make(chan labTrainingRef, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/training/runs":
			fmt.Fprint(w, `{"available":true,"runs":[
				{"source":"tb","run":"base","tags":["train/loss"]},
				{"source":"jobs","run":"other & run","tags":["val/score"]}]}`)
		case "/api/training/series":
			q := r.URL.Query()
			requests <- labTrainingRef{Source: q.Get("source"), Run: q.Get("run"), Tag: q.Get("tag")}
			fmt.Fprint(w, `{"point_count":21,"points":[{"step":0,"value":-5},{"step":10,"value":-2},{"step":100,"value":0}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	var ws widgets
	err := yaml.Unmarshal([]byte(`- type: lab-training
  id: test
  source: tb
  run: base
  tag: train/loss
`), &ws)
	if err != nil {
		t.Fatal(err)
	}
	widget := ws[0].(*labTrainingWidget)
	widget.CollectorURL = server.URL
	widget.initialize()
	widget.update(context.Background())

	forged := &labViewPrefs{Cookie: labCookiePrefs{Widgets: map[string]labWidgetCookiePref{
		"test": {Training: map[int]labTrainingRef{0: {Source: "unknown", Run: "missing", Tag: "forged"}}},
	}}}
	baseline := string(widget.RenderWithPrefs(forged))
	if len(requests) != 1 {
		t.Fatalf("expected one request, got %d", len(requests))
	}
	if got := <-requests; got != (labTrainingRef{Source: "tb", Run: "base", Tag: "train/loss"}) {
		t.Fatalf("invalid preference reached the collector or YAML default lost: %+v", got)
	}
	if !strings.Contains(baseline, "L60.0,") || !strings.Contains(baseline, "最后一步 100") || !strings.Contains(baseline, "21 个采样点") {
		t.Fatalf("expected rendered step coordinates and summary, got %s", baseline)
	}
	if !strings.Contains(baseline, "lab-train-raw-line") || !strings.Contains(baseline, "lab-train-smooth-line") || !strings.Contains(baseline, "平滑 EMA 0.6") {
		t.Fatalf("expected dual-layer smoothed curve and legend, got %s", baseline)
	}

	forged.Cookie.Widgets["test"].Training[0] = labTrainingRef{Source: "jobs", Run: "other & run", Tag: "train/loss"}
	selected := string(widget.RenderWithPrefs(forged))
	if len(requests) != 1 {
		t.Fatalf("expected one request after run switch, got %d", len(requests))
	}
	if got := <-requests; got != (labTrainingRef{Source: "jobs", Run: "other & run", Tag: "val/score"}) ||
		!strings.Contains(selected, `value="val/score" selected`) {
		t.Fatalf("run switch did not choose an available tag: %+v", got)
	}
	widget.RenderWithPrefs(forged)
	if len(requests) != 0 {
		t.Fatal("series cache missed")
	}
}

func TestLabSplitSystemShowsOnlyConfiguredMetrics(t *testing.T) {
	var ws widgets
	if err := yaml.Unmarshal([]byte(`- type: lab-cpu
  display: graph
  metrics: {cores: heatmap}
- type: lab-memory
  display: text
- type: lab-disks
  paths: [/mnt/c]
`), &ws); err != nil {
		t.Fatal(err)
	}
	for i, config := range []struct{ key, expected, excluded string }{
		{"cpu", "lab-heatmap-grid", "可用 4"},
		{"memory", "lab-text-card", "每核占用"},
		{"disks", "C 盘", "CPU 总占用"},
	} {
		widget := ws[i].(*labSystemWidget)
		widget.initialize()
		widget.withError(nil)
		widget.Available = true
		widget.Cores = []labCoreBar{{Index: 0}, {Index: 1}}
		widget.MemAvailGB = 4
		widget.Disks = []labDiskInfo{{IsCDrive: true, FreeGB: 80, TotalGB: 400}}
		output := string(widget.Render())
		if widget.defaultLabKey() != config.key || !strings.Contains(output, config.expected) || strings.Contains(output, config.excluded) {
			t.Errorf("%s rendered unexpected content: %s", config.key, output)
		}
	}
}

func TestLabAntigravityDisplayNames(t *testing.T) {
	if got := formatAgentKind("agy"); got != "Antigravity" {
		t.Fatalf("formatAgentKind(agy) = %q, want Antigravity", got)
	}
	registerTmuxRoles([]labTmuxRole{{Session: "agent-dev", Label: "Antigravity 开发", Pinned: true}, {Session: "agent-job", Label: "Antigravity 任务"}})
	if role, pinned := lookupTmuxRole("agent-dev"); role != "Antigravity 开发" || !pinned {
		t.Fatalf("lookupTmuxRole(agent-dev) = %q, %v", role, pinned)
	}
	if role, pinned := lookupTmuxRole("agent-job"); role != "Antigravity 任务" || pinned {
		t.Fatalf("lookupTmuxRole(agent-job) = %q, %v", role, pinned)
	}
	if role, _ := lookupTmuxRole("unknown"); role != "" {
		t.Fatalf("lookupTmuxRole(unknown) = %q", role)
	}

	raw := gjson.Parse(`{
		"available": true,
		"name": "agy",
		"source": "agy /usage",
		"windows": [{"label":"Gemini","window_minutes":300,"used_percent":40}]
	}`)
	provider := buildUsageProvider(raw, "Antigravity", "agy")
	if provider.Name != "Antigravity" {
		t.Fatalf("provider.Name = %q, want Antigravity", provider.Name)
	}
	if provider.Status != "Antigravity /usage" {
		t.Fatalf("provider.Status = %q, want Antigravity /usage", provider.Status)
	}

	usage := &labUsageWidget{
		EndpointOnline: true,
		Providers:      []labUsageProvider{provider},
	}
	usage.initialize()
	usage.withError(nil)
	rendered := string(usage.Render())
	if strings.Contains(rendered, ">agy<") || strings.Contains(rendered, "agy /usage") || strings.Contains(rendered, `&#34;l&#34;:&#34;agy&#34;`) {
		t.Fatalf("rendered usage widget still exposes raw agy label: %s", rendered)
	}
	if !strings.Contains(rendered, "<strong>Antigravity</strong>") || !strings.Contains(rendered, `&#34;k&#34;:&#34;agy&#34;`) || !strings.Contains(rendered, `&#34;l&#34;:&#34;Antigravity&#34;`) {
		t.Fatalf("rendered usage widget missing Antigravity label or agy key: %s", rendered)
	}
}

func TestLabTrainingEMASmoothingAndTicks(t *testing.T) {
	ema := computeLabTrainingEMA([]float64{10, 20, 30}, 0.6)
	if len(ema) != 3 || math.Abs(ema[0]-10) > 1e-9 || math.Abs(ema[1]-16.25) > 1e-9 {
		t.Fatalf("unexpected EMA values: %+v", ema)
	}
	rawOnly := computeLabTrainingEMA([]float64{10, 20}, 0)
	if rawOnly[0] != 10 || rawOnly[1] != 20 {
		t.Fatalf("expected zero smoothing to preserve raw values, got %+v", rawOnly)
	}

	wVal, sVal, overVal := 0.7, 0.0, 1.5
	if got := resolveTrainingSmoothing(nil, nil); got != defaultLabTrainingSmoothing {
		t.Fatalf("default smoothing = %v, want %v", got, defaultLabTrainingSmoothing)
	}
	if got := resolveTrainingSmoothing(nil, &wVal); got != 0.7 {
		t.Fatalf("widget smoothing = %v, want 0.7", got)
	}
	if got := resolveTrainingSmoothing(&sVal, &wVal); got != 0 {
		t.Fatalf("slot zero smoothing = %v, want 0", got)
	}
	if got := resolveTrainingSmoothing(&overVal, nil); got != 0.99 {
		t.Fatalf("clamped smoothing = %v, want 0.99", got)
	}

	var ws widgets
	if err := yaml.Unmarshal([]byte(`- type: lab-training
  smoothing: 0
  series:
    - source: tb
      run: train
      tag: train/loss
`), &ws); err != nil {
		t.Fatal(err)
	}
	widget := ws[0].(*labTrainingWidget)
	widget.initialize()
	widget.withError(nil)
	widget.available = true
	widget.runs = []labTrainingRun{{Source: "tb", Run: "train", Tags: []string{"train/loss"}}}
	widget.byRun = map[labTrainingRunKey]int{{"tb", "train"}: 0}
	ref := labTrainingRef{Source: "tb", Run: "train", Tag: "train/loss"}
	data := labTrainingSeriesData{Available: true, Count: 150, Steps: []int64{200, 30000}, Values: []float64{0.2, 0.1}}
	widget.curves[ref] = labTrainingCachedSeries{Data: data, Expires: time.Now().Add(time.Minute)}
	renderedZero := string(widget.Render())
	if !strings.Contains(renderedZero, "原始值") || strings.Contains(renderedZero, "平滑 EMA") {
		t.Fatalf("expected smoothing:0 to render raw-only legend, got %s", renderedZero)
	}
	curve := buildLabTrainingCurve("train/loss", data, 0.6)
	if !curve.Available || len(curve.YTicks) < 3 || len(curve.XTicks) < 2 || curve.SmoothingText != "0.6" {
		t.Fatalf("unexpected curve ticks/meta: %+v", curve)
	}
	zeroCurve := buildLabTrainingCurve("train/loss", data, 0)
	if zeroCurve.RawLastText != zeroCurve.SmoothLastText {
		t.Fatalf("expected zero smoothing curve raw==smooth, got %+v", zeroCurve)
	}
}

func TestLabRefreshIntervalAndPartDelta(t *testing.T) {
	if key, ms := resolveLabRefreshForRequest(nil); key != "1s" || ms != 1000 {
		t.Fatalf("default refresh = %q (%d), want 1s (1000)", key, ms)
	}
	req := httptest.NewRequest(http.MethodGet, "/?refresh=5s", nil)
	req.AddCookie(&http.Cookie{Name: labRefreshCookieName, Value: "10s"})
	if key, ms := resolveLabRefreshForRequest(req); key != "5s" || ms != 5000 {
		t.Fatalf("query refresh override = %q (%d), want 5s (5000)", key, ms)
	}
	reqCookieOnly := httptest.NewRequest(http.MethodGet, "/", nil)
	reqCookieOnly.AddCookie(&http.Cookie{Name: labRefreshCookieName, Value: "paused"})
	if key, ms := resolveLabRefreshForRequest(reqCookieOnly); key != "off" || ms != 0 {
		t.Fatalf("cookie paused refresh = %q (%d), want off (0)", key, ms)
	}

	gpu := &labGPUWidget{
		Available:       true,
		VRAMThresholdGB: 7.3,
		TempThresholdC:  80,
		Overview:        labGPUOverview{GPUCount: 1, StatusText: "正常", StatusLevel: "ok"},
		GPUs: []labGPUCard{{
			Index:           0,
			Name:            "NVIDIA GeForce RTX 4070 Laptop GPU",
			ShortName:       "RTX 4070 Laptop",
			PState:          "P8",
			UtilGPU:         12,
			MemUsedGB:       1.50,
			MemTotalGB:      8.0,
			MemUsedMiB:      1536,
			MemTotalMiB:     8192,
			MemPct:          18.75,
			VRAMThresholdGB: 7.3,
			VRAMTickPct:     91.25,
			PowerDraw:       15.2,
			PowerLimit:      140,
			PowerPct:        10.8,
			TempC:           48,
			TempPct:         48,
			TempThresholdC:  80,
			TempTickPct:     80,
			ClockSM:         420,
			ClockMem:        810,
			MaxSMClock:      2600,
			ClockSMPct:      16.1,
			HistorySpan:     "最近 1 小时",
			SparkUtil:       buildLabSparkline("占用", "12%", "峰值 40%", "0–100%", []float64{10, 40, 12}, 0, 100, 0, "", false),
			SparkMem:        buildLabSparkline("显存", "1.50 GB", "峰值 2.0G", "0–8 GB", []float64{1.2, 2.0, 1.5}, 0, 8, 7.3, "7.3G", false),
			SparkPower:      buildLabSparkline("功率", "15.2 W", "峰值 60W", "0–140 W", []float64{15, 60, 15.2}, 0, 140, 0, "", false),
			SparkTemp:       buildLabSparkline("温度", "48°C", "峰值 62°", "0–100°C", []float64{45, 62, 48}, 0, 100, 80, "80°C", false),
		}},
	}
	gpu.setID(1)
	gpu.setLabKey("gpu")
	gpu.initialize()
	gpu.withError(nil)

	pg := &page{
		Slug:        "lab",
		HeadWidgets: widgets{gpu},
	}

	// 1. Initial delta with empty client state returns full widget HTML
	initialDelta := buildLabPageDelta(pg, nil, nil)
	if len(initialDelta.Widgets) != 1 || initialDelta.Widgets[0].HTML == "" {
		t.Fatalf("expected initial delta with 1 full widget HTML, got %+v", initialDelta)
	}

	// 2. Subsequent delta with unchanged widget returns 0 widgets
	stateMap := parseLabPageState(initialDelta.State)
	unchangedDelta := buildLabPageDelta(pg, nil, stateMap)
	if len(unchangedDelta.Widgets) != 0 {
		t.Fatalf("expected 0 changed widgets when state matches, got %+v", unchangedDelta.Widgets)
	}

	// 3. Changing only live GPU utilization & power returns only changed live parts (no sparklines!)
	gpu.GPUs[0].UtilGPU = 35
	gpu.GPUs[0].PowerDraw = 42.5
	gpu.GPUs[0].PowerPct = 30.4
	liveDelta := buildLabPageDelta(pg, nil, stateMap)
	if len(liveDelta.Widgets) != 1 || liveDelta.Widgets[0].HTML != "" {
		t.Fatalf("expected partial parts delta without full HTML, got %+v", liveDelta.Widgets)
	}
	parts := liveDelta.Widgets[0].Parts
	if parts["gpu-0-s-util"] == "" || parts["gpu-0-s-power"] == "" || parts["gpu-0-mt-power"] == "" {
		t.Fatalf("expected util and power live parts in delta, got %+v", parts)
	}
	if _, hasSparks := parts["gpu-0-sparks"]; hasSparks {
		t.Fatalf("expected sparklines part to NOT be resent when curves are unchanged: %+v", parts)
	}
	if _, hasVRAM := parts["gpu-0-s-vram"]; hasVRAM {
		t.Fatalf("expected unchanged vram part to NOT be resent: %+v", parts)
	}
	if !strings.Contains(parts["w-summary"], "占用 35%") || !strings.Contains(parts["w-summary"], "1.5/8G") {
		t.Fatalf("expected w-summary part to carry live collapsed summary, got %q", parts["w-summary"])
	}
}

func TestLabTmuxWindowsPanesAndTailProxy(t *testing.T) {
	oldHome := labHomeDir
	labHomeDir = "/home/user"
	defer func() { labHomeDir = oldHome }()
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tmux":
			fmt.Fprint(w, `{
				"available":true,"stale":false,
				"sessions":[{
					"session_name":"train","windows":2,"attached":1,"created":1795000000,"activity":1795001000,
					"pane":{"tail":["step 90 loss=0.14","step 100 loss=0.12",""],"line_count":3},
					"window_list":[
						{"index":0,"name":"train","active":true,"panes":[
							{"index":0,"active":true,"command":"python3","path":"/home/user/projects/exp1"},
							{"index":1,"active":false,"command":"watch","path":"/home/user"}
						]},
						{"index":1,"name":"shell","active":false,"panes":[
							{"index":0,"active":true,"command":"bash","path":"/home/user/dashboard"}
						]}
					]
				}]
			}`)
		case "/api/tmux/train/tail":
			if got := r.URL.Query().Get("pane"); got != "0.1" {
				t.Fatalf("expected pane=0.1, got %q", got)
			}
			fmt.Fprint(w, `{"session_name":"train","pane":"0.1","tail":["\u001b[32mnvidia-smi\u001b[0m","GPU 0: 42%",""],"stale":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer collector.Close()

	tw := &labTmuxWidget{URL: collector.URL + "/api/tmux"}
	tw.setID(10)
	tw.initialize()
	tw.update(context.Background())
	html := string(tw.Render())
	for _, want := range []string{"train", "python3", "~/projects/exp1", "step 100 loss=0.12", "2w·3p", `data-lab-tmux-pane="0.1"`, `data-lab-tmux-pane="1.0"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in rendered tmux HTML, got %s", want, html)
		}
	}

	app := &application{widgetByID: map[uint64]widget{10: tw}}
	req := httptest.NewRequest(http.MethodGet, "/api/lab/tmux/tail?session=train&pane=0.1&lines=20", nil)
	rec := httptest.NewRecorder()
	app.handleLabTmuxTailRequest(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "nvidia-smi") || !strings.Contains(body, "GPU 0: 42%") || strings.Contains(body, `\u001b`) {
		t.Fatalf("unexpected tail proxy response: %s", body)
	}

	badReq := httptest.NewRequest(http.MethodGet, "/api/lab/tmux/tail?session=../etc&pane=0.1", nil)
	badRec := httptest.NewRecorder()
	app.handleLabTmuxTailRequest(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid session, got %d", badRec.Code)
	}
}

func TestLabTrainingWandbSourceAndTags(t *testing.T) {
	requests := make(chan labTrainingRef, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/training/runs":
			fmt.Fprint(w, `{
				"available":true,
				"sources":[
					{"name":"tb","type":"tensorboard","available":true},
					{"name":"wandb","type":"wandb","available":true}
				],
				"runs":[
					{"source":"wandb","type":"wandb","run":"demo-s1","tags":["lr","train_loss","val/loss"],"updated_at":200},
					{"source":"tb","type":"tensorboard","run":"train","tags":["train/loss"],"updated_at":100}
				]
			}`)
		case "/api/training/series":
			q := r.URL.Query()
			requests <- labTrainingRef{Source: q.Get("source"), Run: q.Get("run"), Tag: q.Get("tag")}
			fmt.Fprint(w, `{"point_count":3,"points":[{"step":1,"value":1.2},{"step":2,"value":0.9},{"step":3,"value":0.6}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var ws widgets
	if err := yaml.Unmarshal([]byte(`- type: lab-training
  id: train-test
  source: wandb
`), &ws); err != nil {
		t.Fatal(err)
	}
	tw := ws[0].(*labTrainingWidget)
	tw.CollectorURL = server.URL
	tw.initialize()
	tw.update(context.Background())

	html := string(tw.Render())
	select {
	case got := <-requests:
		if got != (labTrainingRef{Source: "wandb", Run: "demo-s1", Tag: "train_loss"}) {
			t.Fatalf("unexpected wandb series request: %+v", got)
		}
	default:
		t.Fatal("expected series fetch for wandb run")
	}
	for _, want := range []string{"W&amp;B / demo-s1", `value="train_loss" selected`, `tb / train`} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in rendered training HTML, got %s", want, html)
		}
	}
}

func TestLabServicesStoreSaveOverrideAndReset(t *testing.T) {
	okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer okServer.Close()

	storePath := filepath.Join(t.TempDir(), "services.json")
	sw := &labServicesWidget{
		Key:       "services",
		storePath: storePath,
		Groups: []labServiceGroup{{
			Title: "默认组",
			Services: []labServiceItem{{
				Title:       "初始服务",
				Description: "默认卡片",
				URL:         okServer.URL,
				Icon:        "dashboard",
			}},
		}},
	}
	sw.setID(20)
	if err := sw.initialize(); err != nil {
		t.Fatal(err)
	}
	pg := &page{Slug: "lab"}
	app := &application{
		widgetByID:     map[uint64]widget{20: sw},
		widgetPageByID: map[uint64]*page{20: pg},
	}

	// 1. PUT new service list (including port shortcut) updates widget and persists to services.json
	body := fmt.Sprintf(`{"groups":[{"title":"常用","services":[{"title":"新增面板","url":"%s","description":"自定义说明","icon":"server"},{"title":"端口卡片","url":"8088/foo","optional":true}]}]}`, okServer.URL)
	putReq := httptest.NewRequest(http.MethodPut, "/api/lab/services", strings.NewReader(body))
	putRec := httptest.NewRecorder()
	app.handleLabServicesRequest(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", putRec.Code, putRec.Body.String())
	}

	html := string(sw.Render())
	for _, want := range []string{"新增面板", "端口卡片", "8088/foo", "自定义说明"} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in updated services HTML, got %s", want, html)
		}
	}

	// 2. Freshly initialized widget reads saved services.json override instead of YAML default
	sw2 := &labServicesWidget{
		Key:       "services",
		storePath: storePath,
		Groups: []labServiceGroup{{
			Title:    "默认组",
			Services: []labServiceItem{{Title: "初始服务", URL: okServer.URL}},
		}},
	}
	if err := sw2.initialize(); err != nil {
		t.Fatal(err)
	}
	sw2.withError(nil)
	if got := string(sw2.Render()); !strings.Contains(got, "新增面板") || strings.Contains(got, "初始服务") {
		t.Fatalf("expected saved store to override YAML defaults on init, got %s", got)
	}

	// 3. Reject unsafe URL scheme
	badReq := httptest.NewRequest(http.MethodPut, "/api/lab/services", strings.NewReader(`{"groups":[{"title":"x","services":[{"title":"bad","url":"javascript:alert(1)"}]}]}`))
	badRec := httptest.NewRecorder()
	app.handleLabServicesRequest(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad URL scheme, got %d", badRec.Code)
	}

	// 4. Reset restores YAML default and removes services.json
	resetReq := httptest.NewRequest(http.MethodPut, "/api/lab/services", strings.NewReader(`{"reset":true}`))
	resetRec := httptest.NewRecorder()
	app.handleLabServicesRequest(resetRec, resetReq)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on reset, got %d: %s", resetRec.Code, resetRec.Body.String())
	}
	if got := string(sw.Render()); !strings.Contains(got, "初始服务") || strings.Contains(got, "新增面板") {
		t.Fatalf("expected YAML default restored after reset, got %s", got)
	}
}
