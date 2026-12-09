package glance

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

var labDockerTemplate = mustParseTemplate("lab-docker.html", "widget-base.html")

var (
	labDockerIDRe       = regexp.MustCompile(`^[a-fA-F0-9]{12,64}$`)
	labDockerExitCodeRe = regexp.MustCompile(`(?i)\bexited\s*\((-?\d+)\)`)
)

const (
	labDockerDefaultSockPath  = "/var/run/docker.sock"
	labDockerMaxResponseBytes = 2 << 20   // 2 MB
	labDockerMaxLogBytes      = 512 << 10 // 512 KB
	labDockerMaxStatsBytes    = 256 << 10 // 256 KB
	labDockerActionMaxBody    = 4 << 10   // 4 KB
	labDockerDefaultLogLines  = 50
	labDockerMaxLogLines      = 200
	labDockerDefaultMaxItems  = 8
	labDockerDefaultStatsIntv = 10 * time.Second
	labDockerMinStatsIntv     = 3 * time.Second
	labDockerWarmupStatsIntv  = 1 * time.Second
	labDockerDefaultStatsWait = 150 * time.Millisecond
)

var labDockerAllowedActions = map[string]bool{
	"start":   true,
	"stop":    true,
	"restart": true,
	"pause":   true,
	"unpause": true,
}

var labDockerDestructiveActions = map[string]bool{
	"stop":    true,
	"restart": true,
	"pause":   true,
}

type labDockerPortJSON struct {
	IP          string `json:"IP"`
	PrivatePort uint16 `json:"PrivatePort"`
	PublicPort  uint16 `json:"PublicPort"`
	Type        string `json:"Type"`
}

type labDockerContainerJSON struct {
	ID      string              `json:"Id"`
	Names   []string            `json:"Names"`
	Image   string              `json:"Image"`
	Created int64               `json:"Created"`
	Ports   []labDockerPortJSON `json:"Ports"`
	Labels  map[string]string   `json:"Labels"`
	State   string              `json:"State"`
	Status  string              `json:"Status"`
}

type labDockerStatsJSON struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage  uint64   `json:"total_usage"`
			PercpuUsage []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     uint32 `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64 `json:"usage"`
		Limit uint64 `json:"limit"`
		Stats struct {
			InactiveFile      uint64 `json:"inactive_file"`
			TotalInactiveFile uint64 `json:"total_inactive_file"`
			Cache             uint64 `json:"cache"`
		} `json:"stats"`
	} `json:"memory_stats"`
}

type labDockerCPUSample struct {
	TotalUsage  uint64
	SystemUsage uint64
}

type labDockerContainerStats struct {
	HasCPU        bool
	CPUPct        float64
	CPUText       string
	HasMem        bool
	MemUsedBytes  uint64
	MemLimitBytes uint64
	MemPct        float64
	MemText       string
	MemDetailText string
}

type labDockerContainer struct {
	ID             string
	ShortID        string
	RawName        string
	Name           string
	Image          string
	ShortImage     string
	Stack          string
	Service        string
	Description    string
	URL            string
	URLDynamicHost bool
	PortsText      string
	CreatedAt      int64
	CreatedText    string
	State          string
	StatusRaw      string
	StatusText     string
	StatusDotClass string
	IsAlert        bool
	Priority       int
	Protected      bool
	CanStart       bool
	CanStop        bool
	CanRestart     bool
	CanPause       bool
	CanUnpause     bool
	Stats          labDockerContainerStats
}

type labDockerWidget struct {
	widgetBase       `yaml:",inline"`
	Key              string        `yaml:"id"`
	Display          string        `yaml:"display"`
	SockPath         string        `yaml:"sock-path"`
	RunningOnly      bool          `yaml:"running-only"`
	HideByDefault    bool          `yaml:"hide-by-default"`
	Category         string        `yaml:"category"`
	AllowActions     bool          `yaml:"allow-actions"`
	Protected        []string      `yaml:"protected"`
	ShowStats        *bool         `yaml:"show-stats"`
	StatsInterval    durationField `yaml:"stats-interval"`
	StatsConcurrency int           `yaml:"stats-concurrency"`
	LogLines         int           `yaml:"log-lines"`
	MaxContainers    int           `yaml:"max-containers"`

	mu               sync.Mutex
	httpClient       *http.Client
	baseURL          string
	available        bool
	errHint          string
	containers       []labDockerContainer
	runningCount     int
	pausedCount      int
	stoppedCount     int
	alertCount       int
	statsCache          map[string]labDockerContainerStats
	prevCPU             map[string]labDockerCPUSample
	cpuWarmupTried      map[string]bool
	statsRunning        bool
	statsLastAt         time.Time
	statsInitialWait    time.Duration
	statsWarmupInterval time.Duration
}

func (w *labDockerWidget) defaultLabKey() string { return "docker" }
func (w *labDockerWidget) getLabKey() string     { return w.Key }
func (w *labDockerWidget) setLabKey(k string)    { w.Key = k }

func (w *labDockerWidget) showStatsEnabled() bool {
	return w.ShowStats == nil || *w.ShowStats
}

func (w *labDockerWidget) effectiveStatsInterval() time.Duration {
	d := time.Duration(w.StatsInterval)
	if d <= 0 {
		return labDockerDefaultStatsIntv
	}
	if d < labDockerMinStatsIntv {
		return labDockerMinStatsIntv
	}
	return d
}

func (w *labDockerWidget) effectiveStatsConcurrency() int {
	if w.StatsConcurrency <= 0 {
		return 4
	}
	return min(w.StatsConcurrency, 8)
}

func (w *labDockerWidget) effectiveLogLines() int {
	if w.LogLines <= 0 {
		return labDockerDefaultLogLines
	}
	return min(w.LogLines, labDockerMaxLogLines)
}

func (w *labDockerWidget) effectiveMaxContainers() int {
	if w.MaxContainers <= 0 {
		return labDockerDefaultMaxItems
	}
	return min(w.MaxContainers, 100)
}

func (w *labDockerWidget) initialize() error {
	w.withTitle("Docker 容器").withCacheDuration(5 * time.Second)
	if strings.TrimSpace(w.SockPath) == "" {
		w.SockPath = strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	}
	if w.SockPath == "" {
		w.SockPath = labDockerDefaultSockPath
	}
	w.StatsConcurrency = w.effectiveStatsConcurrency()
	w.LogLines = w.effectiveLogLines()
	w.MaxContainers = w.effectiveMaxContainers()
	if w.statsInitialWait <= 0 {
		w.statsInitialWait = labDockerDefaultStatsWait
	}
	if w.statsCache == nil {
		w.statsCache = make(map[string]labDockerContainerStats)
	}
	if w.prevCPU == nil {
		w.prevCPU = make(map[string]labDockerCPUSample)
	}
	if w.cpuWarmupTried == nil {
		w.cpuWarmupTried = make(map[string]bool)
	}

	client, baseURL, err := buildLabDockerHTTPClient(w.SockPath)
	if err != nil {
		return err
	}
	w.httpClient = client
	w.baseURL = baseURL
	return nil
}

func buildLabDockerHTTPClient(source string) (*http.Client, string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		source = labDockerDefaultSockPath
	}

	if strings.HasPrefix(source, "tcp://") || strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		baseURL, err := dockerContainersRemoteSourceURL(source)
		if err != nil {
			return nil, "", err
		}
		client := &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:    8,
				IdleConnTimeout: 30 * time.Second,
			},
		}
		return client, baseURL, nil
	}

	if strings.HasPrefix(source, "unix://") {
		sockPath := strings.TrimPrefix(source, "unix://")
		if sockPath == "" {
			return nil, "", errors.New("invalid docker unix socket path")
		}
		source = sockPath
	} else if strings.Contains(source, "://") {
		return nil, "", fmt.Errorf("unsupported docker host scheme: %s", source)
	}

	dialer := &net.Dialer{Timeout: 3 * time.Second}
	client := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:    8,
			IdleConnTimeout: 30 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", source)
			},
		},
	}
	return client, "http://docker", nil
}

func (w *labDockerWidget) ensureClient() (*http.Client, string, error) {
	w.mu.Lock()
	client, baseURL := w.httpClient, w.baseURL
	sock := w.SockPath
	w.mu.Unlock()
	if client != nil && baseURL != "" {
		return client, baseURL, nil
	}
	newClient, newBaseURL, err := buildLabDockerHTTPClient(sock)
	if err != nil {
		return nil, "", err
	}
	w.mu.Lock()
	if w.httpClient == nil {
		w.httpClient = newClient
		w.baseURL = newBaseURL
	}
	client, baseURL = w.httpClient, w.baseURL
	w.mu.Unlock()
	return client, baseURL, nil
}

func (w *labDockerWidget) fetchContainersFromDaemon(ctx context.Context) ([]labDockerContainerJSON, error) {
	client, baseURL, err := w.ensureClient()
	if err != nil {
		return nil, err
	}

	fetchAll := ternary(w.RunningOnly, "false", "true")
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/containers/json?all="+fetchAll, nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := readAllLimited(resp.Body, labDockerMaxResponseBytes)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docker API HTTP %d: %s", resp.StatusCode, extractDockerErrorMsg(resp.StatusCode, body))
	}

	var list []labDockerContainerJSON
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("decoding docker containers: %w", err)
	}

	filtered := make([]labDockerContainerJSON, 0, len(list))
	for i := range list {
		c := &list[i]
		if w.isContainerHidden(c) {
			continue
		}
		if w.Category != "" && strings.TrimSpace(c.Labels[dockerContainerLabelCategory]) != w.Category {
			continue
		}
		filtered = append(filtered, *c)
	}
	return filtered, nil
}

func (w *labDockerWidget) isContainerHidden(c *labDockerContainerJSON) bool {
	if c.Labels != nil {
		if v := strings.TrimSpace(c.Labels[dockerContainerLabelHide]); v != "" {
			return stringToBool(strings.ToLower(v))
		}
	}
	return w.HideByDefault
}

func (w *labDockerWidget) isProtectedContainer(c *labDockerContainerJSON) bool {
	if c.Labels != nil {
		if v := strings.TrimSpace(c.Labels["glance.protected"]); v != "" && stringToBool(strings.ToLower(v)) {
			return true
		}
	}
	if len(w.Protected) == 0 {
		return false
	}

	rawName := dockerRawContainerName(c)
	displayName := ""
	if c.Labels != nil {
		displayName = strings.TrimSpace(c.Labels[dockerContainerLabelName])
	}
	service := ""
	if c.Labels != nil {
		service = strings.TrimSpace(c.Labels["com.docker.compose.service"])
	}
	shortID := c.ID
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}

	candidates := []string{rawName, c.ID, shortID, service, displayName}
	for _, pat := range w.Protected {
		pat = strings.ToLower(strings.TrimSpace(pat))
		if pat == "" {
			continue
		}
		for _, cand := range candidates {
			cand = strings.ToLower(strings.TrimSpace(cand))
			if cand == "" {
				continue
			}
			if cand == pat {
				return true
			}
			if matched, err := path.Match(pat, cand); err == nil && matched {
				return true
			}
		}
	}
	return false
}

func dockerRawContainerName(c *labDockerContainerJSON) string {
	if len(c.Names) == 0 {
		return ""
	}
	return strings.TrimLeft(strings.TrimSpace(c.Names[0]), "/")
}

func formatDockerShortImage(image string) string {
	if idx := strings.Index(image, "@sha256:"); idx >= 0 {
		return image[:idx]
	}
	return image
}

func sanitizeDockerContainerURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return parsed.String()
}

func isDockerLocalHostURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(parsed.Hostname())) {
	case "localhost", "127.0.0.1", "0.0.0.0", "::1":
		return true
	default:
		return false
	}
}

func formatDockerPorts(ports []labDockerPortJSON) string {
	if len(ports) == 0 {
		return ""
	}
	seen := make(map[string]bool, len(ports))
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		if p.PublicPort == 0 {
			continue
		}
		var label string
		if p.PublicPort == p.PrivatePort || p.PrivatePort == 0 {
			label = fmt.Sprintf(":%d", p.PublicPort)
		} else {
			label = fmt.Sprintf(":%d→%d", p.PublicPort, p.PrivatePort)
		}
		if proto := strings.ToLower(strings.TrimSpace(p.Type)); proto != "" && proto != "tcp" {
			label += "/" + proto
		}
		if !seen[label] {
			seen[label] = true
			out = append(out, label)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func classifyDockerState(state, status string) (text, dotClass string, alert bool, priority int) {
	st := strings.ToLower(strings.TrimSpace(state))
	lowerStatus := strings.ToLower(status)

	switch st {
	case "running":
		if strings.Contains(lowerStatus, "(unhealthy)") {
			return "异常", "lab-status-alert", true, 0
		}
		if strings.Contains(lowerStatus, "(health: starting)") {
			return "启动中", "lab-status-warn", false, 2
		}
		return "运行中", "lab-status-ok", false, 3
	case "dead":
		return "已故障", "lab-status-alert", true, 0
	case "restarting":
		return "重启中", "lab-status-warn", false, 1
	case "paused":
		return "已暂停", "lab-status-warn", false, 4
	case "created":
		return "已创建", "lab-status-idle", false, 5
	case "exited":
		if m := labDockerExitCodeRe.FindStringSubmatch(status); len(m) == 2 {
			if code, err := strconv.Atoi(m[1]); err == nil && code != 0 {
				return "异常退出", "lab-status-alert", true, 0
			}
		}
		return "已停止", "lab-status-idle", false, 6
	default:
		if st == "" {
			st = "未知"
		}
		return st, "lab-status-idle", false, 6
	}
}

func (w *labDockerWidget) buildContainerModel(c *labDockerContainerJSON, cachedStats labDockerContainerStats, hasStats bool) labDockerContainer {
	rawName := dockerRawContainerName(c)
	displayName := rawName
	var stack, service, desc, linkURL string
	if c.Labels != nil {
		if v := strings.TrimSpace(c.Labels[dockerContainerLabelName]); v != "" {
			displayName = v
		}
		stack = strings.TrimSpace(c.Labels["com.docker.compose.project"])
		service = strings.TrimSpace(c.Labels["com.docker.compose.service"])
		desc = strings.TrimSpace(c.Labels[dockerContainerLabelDescription])
		linkURL = sanitizeDockerContainerURL(c.Labels[dockerContainerLabelURL])
	}
	if displayName == "" {
		if len(c.ID) >= 12 {
			displayName = c.ID[:12]
		} else {
			displayName = "未命名"
		}
	}

	shortID := c.ID
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}

	state := strings.ToLower(strings.TrimSpace(c.State))
	statusText, dotClass, isAlert, priority := classifyDockerState(state, c.Status)
	protected := w.isProtectedContainer(c)

	var canStart, canStop, canRestart, canPause, canUnpause bool
	if w.AllowActions {
		canStart = state == "exited" || state == "created" || state == "dead"
		canStop = !protected && (state == "running" || state == "paused" || state == "restarting")
		canRestart = !protected && (state == "running" || state == "paused" || state == "exited" || state == "restarting")
		canPause = !protected && state == "running"
		canUnpause = state == "paused"
	}

	var stats labDockerContainerStats
	if state == "running" && hasStats {
		stats = cachedStats
	}

	return labDockerContainer{
		ID:             c.ID,
		ShortID:        shortID,
		RawName:        rawName,
		Name:           displayName,
		Image:          c.Image,
		ShortImage:     formatDockerShortImage(c.Image),
		Stack:          stack,
		Service:        service,
		Description:    desc,
		URL:            linkURL,
		URLDynamicHost: linkURL != "" && isDockerLocalHostURL(linkURL),
		PortsText:      formatDockerPorts(c.Ports),
		CreatedAt:      c.Created,
		CreatedText:    formatRelativeTimeCN(c.Created),
		State:          state,
		StatusRaw:      strings.TrimSpace(c.Status),
		StatusText:     statusText,
		StatusDotClass: dotClass,
		IsAlert:        isAlert,
		Priority:       priority,
		Protected:      protected,
		CanStart:       canStart,
		CanStop:        canStop,
		CanRestart:     canRestart,
		CanPause:       canPause,
		CanUnpause:     canUnpause,
		Stats:          stats,
	}
}

func summarizeDockerError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, os.ErrPermission) {
		return "无权限访问 Docker socket（需加入 docker 组或挂载只读代理）"
	}
	if errors.Is(err, os.ErrNotExist) {
		return "未找到 Docker socket（未启动 Docker 或未挂载 docker.sock）"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Docker 请求超时"
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "permission denied"):
		return "无权限访问 Docker socket（需加入 docker 组或挂载只读代理）"
	case strings.Contains(lower, "no such file or directory"):
		return "未找到 Docker socket（未启动 Docker 或未挂载 docker.sock）"
	case strings.Contains(lower, "connection refused"):
		return "Docker 连接被拒绝"
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded"):
		return "Docker 请求超时"
	case strings.Contains(lower, "http 403"):
		return "Docker 接口拒绝访问 (403)"
	default:
		return "无法连接 Docker 守护进程"
	}
}

func (w *labDockerWidget) update(ctx context.Context) {
	defer func() {
		w.withError(nil).scheduleNextUpdate()
	}()

	rawList, err := w.fetchContainersFromDaemon(ctx)
	if err != nil {
		w.mu.Lock()
		w.available = false
		w.errHint = summarizeDockerError(err)
		w.containers = nil
		w.runningCount = 0
		w.pausedCount = 0
		w.stoppedCount = 0
		w.alertCount = 0
		w.mu.Unlock()
		return
	}

	runningIDs := make([]string, 0, len(rawList))
	runningSet := make(map[string]bool, len(rawList))

	w.mu.Lock()
	if w.statsCache == nil {
		w.statsCache = make(map[string]labDockerContainerStats)
	}
	if w.prevCPU == nil {
		w.prevCPU = make(map[string]labDockerCPUSample)
	}
	if w.cpuWarmupTried == nil {
		w.cpuWarmupTried = make(map[string]bool)
	}

	items := make([]labDockerContainer, 0, len(rawList))
	var runningCnt, pausedCnt, stoppedCnt, alertCnt int

	for i := range rawList {
		raw := &rawList[i]
		cached, ok := w.statsCache[raw.ID]
		item := w.buildContainerModel(raw, cached, ok)
		items = append(items, item)

		switch item.State {
		case "running":
			runningCnt++
			runningIDs = append(runningIDs, raw.ID)
			runningSet[raw.ID] = true
		case "paused":
			pausedCnt++
		default:
			stoppedCnt++
		}
		if item.IsAlert {
			alertCnt++
		}
	}

	// Prune cached stats and CPU baseline samples for containers no longer running
	for id := range w.statsCache {
		if !runningSet[id] {
			delete(w.statsCache, id)
		}
	}
	for id := range w.prevCPU {
		if !runningSet[id] {
			delete(w.prevCPU, id)
		}
	}
	for id := range w.cpuWarmupTried {
		if !runningSet[id] {
			delete(w.cpuWarmupTried, id)
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Priority != items[j].Priority {
			return items[i].Priority < items[j].Priority
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})

	w.available = true
	w.errHint = ""
	w.containers = items
	w.runningCount = runningCnt
	w.pausedCount = pausedCnt
	w.stoppedCount = stoppedCnt
	w.alertCount = alertCnt

	needsCPUWarmup := false
	for _, id := range runningIDs {
		if _, hasPrev := w.prevCPU[id]; hasPrev && !w.statsCache[id].HasCPU && !w.cpuWarmupTried[id] {
			needsCPUWarmup = true
			break
		}
	}
	statsInterval := w.effectiveStatsInterval()
	if needsCPUWarmup {
		warmupIntv := w.statsWarmupInterval
		if warmupIntv <= 0 {
			warmupIntv = labDockerWarmupStatsIntv
		}
		if warmupIntv < statsInterval {
			statsInterval = warmupIntv
		}
	}

	shouldFetchStats := w.showStatsEnabled() && len(runningIDs) > 0 && !w.statsRunning &&
		(w.statsLastAt.IsZero() || time.Since(w.statsLastAt) >= statsInterval)
	waitForStats := w.statsLastAt.IsZero() || needsCPUWarmup
	waitDur := w.statsInitialWait
	if waitDur <= 0 {
		waitDur = labDockerDefaultStatsWait
	}
	conc := w.effectiveStatsConcurrency()
	client := w.httpClient
	baseURL := w.baseURL

	var prevCPUSnap map[string]labDockerCPUSample
	var prevStatsSnap map[string]labDockerContainerStats
	if shouldFetchStats {
		w.statsRunning = true
		prevCPUSnap = make(map[string]labDockerCPUSample, len(runningIDs))
		prevStatsSnap = make(map[string]labDockerContainerStats, len(runningIDs))
		for _, id := range runningIDs {
			if p, ok := w.prevCPU[id]; ok {
				prevCPUSnap[id] = p
			}
			if st, ok := w.statsCache[id]; ok {
				prevStatsSnap[id] = st
			}
		}
	}
	w.mu.Unlock()

	if shouldFetchStats {
		done := w.startStatsRefresh(client, baseURL, runningIDs, conc, prevCPUSnap, prevStatsSnap)
		if waitForStats {
			timer := time.NewTimer(waitDur)
			select {
			case <-done:
				timer.Stop()
			case <-timer.C:
			}
		}
	}
}

func (w *labDockerWidget) startStatsRefresh(
	client *http.Client,
	baseURL string,
	ids []string,
	concurrency int,
	prevCPUSnap map[string]labDockerCPUSample,
	prevStatsSnap map[string]labDockerContainerStats,
) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)

		type statsResult struct {
			id          string
			stats       labDockerContainerStats
			sample      labDockerCPUSample
			hasSamp     bool
			triedWarmup bool
			ok          bool
		}

		results := make([]statsResult, len(ids))
		sem := make(chan struct{}, concurrency)
		var wg sync.WaitGroup

		for i, id := range ids {
			wg.Add(1)
			go func(idx int, cid string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				prevCPU, hasPrevCPU := prevCPUSnap[cid]
				triedWarmup := hasPrevCPU && !prevStatsSnap[cid].HasCPU
				s, err := fetchLabDockerStats(client, baseURL, cid)
				if err != nil {
					results[idx] = statsResult{
						id:          cid,
						triedWarmup: triedWarmup,
					}
					return
				}
				computed, newSample := computeLabDockerStats(s, prevCPU, hasPrevCPU, prevStatsSnap[cid])
				results[idx] = statsResult{
					id:          cid,
					stats:       computed,
					sample:      newSample,
					hasSamp:     s.CPUStats.SystemCPUUsage > 0,
					triedWarmup: triedWarmup,
					ok:          true,
				}
			}(i, id)
		}
		wg.Wait()

		w.mu.Lock()
		runningNow := make(map[string]int, len(w.containers))
		for idx := range w.containers {
			if w.containers[idx].State == "running" {
				runningNow[w.containers[idx].ID] = idx
			}
		}
		for _, res := range results {
			cIdx, stillRunning := runningNow[res.id]
			if !stillRunning {
				continue
			}
			if res.triedWarmup {
				w.cpuWarmupTried[res.id] = true
			}
			if !res.ok {
				continue
			}
			w.statsCache[res.id] = res.stats
			if res.hasSamp {
				w.prevCPU[res.id] = res.sample
			}
			w.containers[cIdx].Stats = res.stats
		}
		w.statsLastAt = time.Now()
		w.statsRunning = false
		w.mu.Unlock()
	}()
	return done
}

func fetchLabDockerStats(client *http.Client, baseURL, id string) (*labDockerStatsJSON, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()

	endpoint := fmt.Sprintf("%s/containers/%s/stats?stream=false&one-shot=true", baseURL, url.PathEscape(id))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := readAllLimited(resp.Body, labDockerMaxStatsBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docker stats HTTP %d", resp.StatusCode)
	}

	var parsed labDockerStatsJSON
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}

func computeLabDockerStats(
	s *labDockerStatsJSON,
	savedPrev labDockerCPUSample,
	hasSavedPrev bool,
	prevCached labDockerContainerStats,
) (labDockerContainerStats, labDockerCPUSample) {
	var out labDockerContainerStats

	curTotal := s.CPUStats.CPUUsage.TotalUsage
	curSys := s.CPUStats.SystemCPUUsage
	newSample := labDockerCPUSample{TotalUsage: curTotal, SystemUsage: curSys}

	onlineCPUs := s.CPUStats.OnlineCPUs
	if onlineCPUs == 0 {
		onlineCPUs = uint32(len(s.CPUStats.CPUUsage.PercpuUsage))
	}
	if onlineCPUs == 0 {
		onlineCPUs = 1
	}

	var preTotal, preSys uint64
	var havePrev bool
	if hasSavedPrev && curSys > savedPrev.SystemUsage && curTotal >= savedPrev.TotalUsage {
		preTotal = savedPrev.TotalUsage
		preSys = savedPrev.SystemUsage
		havePrev = true
	} else if s.PreCPUStats.SystemCPUUsage > 0 && curSys > s.PreCPUStats.SystemCPUUsage && curTotal >= s.PreCPUStats.CPUUsage.TotalUsage {
		preTotal = s.PreCPUStats.CPUUsage.TotalUsage
		preSys = s.PreCPUStats.SystemCPUUsage
		havePrev = true
	}

	if havePrev {
		cpuDelta := float64(curTotal - preTotal)
		sysDelta := float64(curSys - preSys)
		if sysDelta > 0 && cpuDelta >= 0 {
			pct := (cpuDelta / sysDelta) * float64(onlineCPUs) * 100.0
			if !math.IsNaN(pct) && !math.IsInf(pct, 0) && pct >= 0 {
				out.HasCPU = true
				out.CPUPct = pct
				out.CPUText = fmt.Sprintf("%.1f%%", pct)
			}
		}
	} else if prevCached.HasCPU && hasSavedPrev && curSys == savedPrev.SystemUsage {
		out.HasCPU = true
		out.CPUPct = prevCached.CPUPct
		out.CPUText = prevCached.CPUText
	}

	used := s.MemoryStats.Usage
	var reclaimable uint64
	switch {
	case s.MemoryStats.Stats.InactiveFile > 0:
		reclaimable = s.MemoryStats.Stats.InactiveFile
	case s.MemoryStats.Stats.TotalInactiveFile > 0:
		reclaimable = s.MemoryStats.Stats.TotalInactiveFile
	case s.MemoryStats.Stats.Cache > 0:
		reclaimable = s.MemoryStats.Stats.Cache
	}
	if used > reclaimable {
		used -= reclaimable
	} else {
		used = 0
	}

	if s.MemoryStats.Usage > 0 || s.MemoryStats.Limit > 0 {
		out.HasMem = true
		out.MemUsedBytes = used
		out.MemLimitBytes = s.MemoryStats.Limit
		out.MemText = formatBytesShort(float64(used))
		if s.MemoryStats.Limit > 0 {
			out.MemPct = clampPct(float64(used) / float64(s.MemoryStats.Limit) * 100.0)
			out.MemDetailText = fmt.Sprintf("%s / %s (%.1f%%)", out.MemText, formatBytesShort(float64(s.MemoryStats.Limit)), out.MemPct)
		} else {
			out.MemDetailText = out.MemText
		}
	}

	return out, newSample
}

type labDockerViewModel struct {
	labViewHeader
	WidgetID      uint64
	Available     bool
	ErrorHint     string
	DisplayMode   string
	AllowActions  bool
	ShowStats     bool
	LogLines      int
	MaxContainers int
	RunningCount  int
	PausedCount   int
	StoppedCount  int
	AlertCount    int
	Containers    []labDockerContainer
}

func buildDockerSummary(avail bool, running, total, alerts int) template.HTML {
	if !avail {
		return template.HTML(labSummarySpan("lab-text-alert", "暂不可用"))
	}
	summary := fmt.Sprintf("运行 %d/%d", running, total)
	if alerts > 0 {
		summary += " · " + labSummarySpan("lab-text-alert", fmt.Sprintf("%d 异常", alerts))
	}
	return template.HTML(summary)
}

func (w *labDockerWidget) RenderWithPrefs(prefs *labViewPrefs) template.HTML {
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
	avail := w.available
	errHint := w.errHint
	running := w.runningCount
	paused := w.pausedCount
	stopped := w.stoppedCount
	alerts := w.alertCount
	containers := make([]labDockerContainer, len(w.containers))
	copy(containers, w.containers)
	w.mu.Unlock()

	vm := labDockerViewModel{
		labViewHeader: labViewHeader{
			widgetBase:    &w.widgetBase,
			HeaderIcon:    renderLabIcon(labWidgetDefaultIcon(w.Type), "lab-icon-title"),
			WidgetKey:     key,
			Summary:       buildDockerSummary(avail, running, len(containers), alerts),
			CustomizeJSON: resolved.CustomizeJSON,
			Customized:    resolved.IsCustomized,
		},
		WidgetID:      w.GetID(),
		Available:     avail,
		ErrorHint:     errHint,
		DisplayMode:   resolved.Display,
		AllowActions:  w.AllowActions,
		ShowStats:     w.showStatsEnabled(),
		LogLines:      w.effectiveLogLines(),
		MaxContainers: w.effectiveMaxContainers(),
		RunningCount:  running,
		PausedCount:   paused,
		StoppedCount:  stopped,
		AlertCount:    alerts,
		Containers:    containers,
	}
	return executeTemplateIsolated(labDockerTemplate, vm)
}

func (w *labDockerWidget) Render() template.HTML {
	return w.RenderWithPrefs(nil)
}

func isLikelyDockerMultiplexedStream(raw []byte) bool {
	if len(raw) < 8 {
		return false
	}
	pos := 0
	frames := 0
	for pos+8 <= len(raw) && frames < 4 {
		streamType := raw[pos]
		if streamType > 2 || raw[pos+1] != 0 || raw[pos+2] != 0 || raw[pos+3] != 0 {
			return false
		}
		size := int(binary.BigEndian.Uint32(raw[pos+4 : pos+8]))
		if size < 0 {
			return false
		}
		frames++
		next := pos + 8 + size
		if next >= len(raw) {
			return true
		}
		pos = next
	}
	return frames > 0
}

func extractDockerMultiplexedPayload(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	pos := 0
	for pos+8 <= len(raw) {
		streamType := raw[pos]
		if streamType > 2 || raw[pos+1] != 0 || raw[pos+2] != 0 || raw[pos+3] != 0 {
			// Fallback to appending remaining text if framing desyncs
			b.Write(raw[pos:])
			break
		}
		size := int(binary.BigEndian.Uint32(raw[pos+4 : pos+8]))
		payloadStart := pos + 8
		if size < 0 || payloadStart+size > len(raw) {
			// Gracefully handle truncated trailing frame when response hit size limit
			b.Write(raw[payloadStart:])
			break
		}
		b.Write(raw[payloadStart : payloadStart+size])
		pos = payloadStart + size
	}
	return b.String()
}

func sanitizeDockerLogLine(line string) string {
	if strings.ContainsRune(line, '\r') {
		parts := strings.Split(line, "\r")
		selected := ""
		for i := len(parts) - 1; i >= 0; i-- {
			if parts[i] != "" {
				selected = parts[i]
				break
			}
		}
		line = selected
	}
	line = stripANSI(line)
	var b strings.Builder
	b.Grow(len(line))
	for _, r := range line {
		if r == '\t' || (r >= 0x20 && r != 0x7f) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func decodeDockerLogStream(contentType string, raw []byte, maxLines int) []string {
	if len(raw) == 0 {
		return nil
	}
	ct := strings.ToLower(strings.TrimSpace(contentType))
	var text string
	switch {
	case strings.Contains(ct, "multiplexed-stream"):
		text = extractDockerMultiplexedPayload(raw)
	case strings.Contains(ct, "raw-stream"):
		text = string(raw)
	default:
		if isLikelyDockerMultiplexedStream(raw) {
			text = extractDockerMultiplexedPayload(raw)
		} else {
			text = string(raw)
		}
	}

	text = strings.ReplaceAll(text, "\r\n", "\n")
	rawLines := strings.Split(text, "\n")
	lines := make([]string, 0, len(rawLines))
	for _, ln := range rawLines {
		lines = append(lines, sanitizeDockerLogLine(ln))
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines
}

func (a *application) findLabDockerWidget(widgetID uint64) (*labDockerWidget, *page) {
	if widgetID > 0 {
		if w, ok := a.widgetByID[widgetID]; ok {
			if dw, ok := w.(*labDockerWidget); ok {
				return dw, a.widgetPageByID[widgetID]
			}
		}
		return nil, nil
	}

	var bestID uint64
	var bestWidget *labDockerWidget
	for id, w := range a.widgetByID {
		dw, ok := w.(*labDockerWidget)
		if !ok {
			continue
		}
		if bestWidget == nil || id < bestID {
			bestID = id
			bestWidget = dw
		}
	}
	if bestWidget == nil {
		return nil, nil
	}
	return bestWidget, a.widgetPageByID[bestID]
}

func (w *labDockerWidget) hasCachedVisibleContainer(id string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.containers {
		c := &w.containers[i]
		if c.ID == id || (len(id) >= 12 && strings.HasPrefix(c.ID, id)) {
			return c.ID, true
		}
	}
	return "", false
}

func (w *labDockerWidget) lookupLiveContainer(ctx context.Context, id string) (*labDockerContainerJSON, error) {
	list, err := w.fetchContainersFromDaemon(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			c := list[i]
			return &c, nil
		}
	}
	if len(id) >= 12 {
		var matched *labDockerContainerJSON
		for i := range list {
			if strings.HasPrefix(list[i].ID, id) {
				if matched != nil {
					return nil, nil
				}
				c := list[i]
				matched = &c
			}
		}
		return matched, nil
	}
	return nil, nil
}

func extractDockerErrorMsg(status int, body []byte) string {
	if len(body) > 0 && gjson.ValidBytes(body) {
		if msg := cleanSingleLineText(gjson.GetBytes(body, "message").String()); msg != "" {
			return msg
		}
	}
	return fmt.Sprintf("Docker 返回 HTTP %d", status)
}

func (a *application) handleLabDockerLogsRequest(w http.ResponseWriter, r *http.Request) {
	if a.handleUnauthorizedResponse(w, r, showUnauthorizedJSON) {
		return
	}

	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if !labDockerIDRe.MatchString(id) {
		writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "无效的容器 ID"})
		return
	}

	var widgetID uint64
	if rawWidget := strings.TrimSpace(r.URL.Query().Get("widget")); rawWidget != "" {
		parsed, err := strconv.ParseUint(rawWidget, 10, 64)
		if err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "无效的组件 ID"})
			return
		}
		widgetID = parsed
	}

	dw, _ := a.findLabDockerWidget(widgetID)
	if dw == nil {
		writeJSONResponse(w, http.StatusNotFound, map[string]any{"error": "未找到 Docker 组件"})
		return
	}

	lines := dw.effectiveLogLines()
	if rawLines := strings.TrimSpace(r.URL.Query().Get("lines")); rawLines != "" {
		parsed, err := strconv.Atoi(rawLines)
		if err != nil || parsed < 1 {
			writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "无效的日志行数"})
			return
		}
		lines = min(parsed, labDockerMaxLogLines)
	}

	targetID, visible := dw.hasCachedVisibleContainer(id)
	if !visible {
		live, err := dw.lookupLiveContainer(r.Context(), id)
		if err != nil {
			writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": summarizeDockerError(err)})
			return
		}
		if live == nil {
			writeJSONResponse(w, http.StatusNotFound, map[string]any{"error": "容器不存在或已隐藏"})
			return
		}
		targetID = live.ID
	}

	client, baseURL, err := dw.ensureClient()
	if err != nil {
		writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": summarizeDockerError(err)})
		return
	}

	reqCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	endpoint := fmt.Sprintf("%s/containers/%s/logs?stdout=1&stderr=1&tail=%d&timestamps=0", baseURL, url.PathEscape(targetID), lines)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		writeJSONResponse(w, http.StatusInternalServerError, map[string]any{"error": "创建日志请求失败"})
		return
	}

	resp, err := client.Do(req)
	if err != nil {
		writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": summarizeDockerError(err)})
		return
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, labDockerMaxLogBytes))
	if err != nil {
		writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": "读取日志流失败"})
		return
	}
	if resp.StatusCode == http.StatusNotFound {
		writeJSONResponse(w, http.StatusNotFound, map[string]any{"error": "容器不存在"})
		return
	}
	if resp.StatusCode != http.StatusOK {
		writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": extractDockerErrorMsg(resp.StatusCode, raw)})
		return
	}

	decoded := decodeDockerLogStream(resp.Header.Get("Content-Type"), raw, lines)
	if decoded == nil {
		decoded = []string{}
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"id":         targetID,
		"lines":      decoded,
		"line_count": len(decoded),
		"fetched_at": time.Now().Unix(),
	})
}

func (a *application) handleLabDockerActionRequest(w http.ResponseWriter, r *http.Request) {
	if a.handleUnauthorizedResponse(w, r, showUnauthorizedJSON) {
		return
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
		writeJSONResponse(w, http.StatusForbidden, map[string]any{"error": "拒绝跨源请求"})
		return
	}
	if mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(r.Header.Get("Content-Type"))); err != nil || !strings.EqualFold(mediaType, "application/json") {
		writeJSONResponse(w, http.StatusUnsupportedMediaType, map[string]any{"error": "仅接受 application/json 请求"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, labDockerActionMaxBody)
	var reqBody struct {
		WidgetID uint64 `json:"widget_id"`
		ID       string `json:"id"`
		Action   string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "请求格式无效"})
		return
	}

	reqBody.ID = strings.TrimSpace(reqBody.ID)
	reqBody.Action = strings.ToLower(strings.TrimSpace(reqBody.Action))

	if !labDockerIDRe.MatchString(reqBody.ID) {
		writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "无效的容器 ID"})
		return
	}
	if !labDockerAllowedActions[reqBody.Action] {
		writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "不支持的操作类型"})
		return
	}

	dw, pg := a.findLabDockerWidget(reqBody.WidgetID)
	if dw == nil {
		writeJSONResponse(w, http.StatusNotFound, map[string]any{"error": "未找到 Docker 组件"})
		return
	}

	if !dw.AllowActions {
		writeJSONResponse(w, http.StatusForbidden, map[string]any{"error": "容器控制未启用，请在 glance.yml 中设置 allow-actions: true"})
		return
	}

	live, err := dw.lookupLiveContainer(r.Context(), reqBody.ID)
	if err != nil {
		writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": summarizeDockerError(err)})
		return
	}
	if live == nil {
		writeJSONResponse(w, http.StatusNotFound, map[string]any{"error": "容器不存在或已隐藏"})
		return
	}

	if labDockerDestructiveActions[reqBody.Action] && dw.isProtectedContainer(live) {
		writeJSONResponse(w, http.StatusForbidden, map[string]any{"error": "该容器已受保护，禁止在页面中停止、重启或暂停"})
		return
	}

	client, baseURL, err := dw.ensureClient()
	if err != nil {
		writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": summarizeDockerError(err)})
		return
	}

	timeout := 15 * time.Second
	endpoint := fmt.Sprintf("%s/containers/%s/%s", baseURL, url.PathEscape(live.ID), reqBody.Action)
	if reqBody.Action == "stop" || reqBody.Action == "restart" {
		endpoint += "?t=10"
		timeout = 25 * time.Second
	}

	actCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	actReq, err := http.NewRequestWithContext(actCtx, http.MethodPost, endpoint, nil)
	if err != nil {
		writeJSONResponse(w, http.StatusInternalServerError, map[string]any{"error": "创建 Docker 操作请求失败"})
		return
	}

	resp, err := client.Do(actReq)
	if err != nil {
		writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": summarizeDockerError(err)})
		return
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusNotModified, http.StatusOK:
		// Success (204 normal, 304 already in target state)
	case http.StatusForbidden:
		writeJSONResponse(w, http.StatusForbidden, map[string]any{"error": "Docker 代理拒绝写操作 (403)，请检查权限配置"})
		return
	case http.StatusNotFound:
		writeJSONResponse(w, http.StatusNotFound, map[string]any{"error": extractDockerErrorMsg(resp.StatusCode, body)})
		return
	case http.StatusConflict:
		writeJSONResponse(w, http.StatusConflict, map[string]any{"error": extractDockerErrorMsg(resp.StatusCode, body)})
		return
	default:
		writeJSONResponse(w, http.StatusBadGateway, map[string]any{"error": extractDockerErrorMsg(resp.StatusCode, body)})
		return
	}

	func() {
		if pg != nil {
			pg.mu.Lock()
			defer pg.mu.Unlock()
		}
		dw.update(r.Context())
	}()

	writeJSONResponse(w, http.StatusOK, map[string]any{
		"ok":     true,
		"id":     live.ID,
		"action": reqBody.Action,
	})
}
