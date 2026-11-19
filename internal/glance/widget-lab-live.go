package glance

import (
	"context"
	"fmt"
	"html/template"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

const labCollectorBaseURL = "http://127.0.0.1:8002"

var labLiveTemplate = mustParseTemplate("lab-live.html", "widget-base.html")

type labLiveEntry struct {
	Name        string
	Icon        string
	Description string
	Status      string
	State       string
	Time        string
	Preview     string
	Output      string
	Progress    *labLiveProgress
}

type labLiveProgress struct {
	Percent float64
	Raw     string
}

type labLiveGroup struct {
	Key, Label string
	Available  bool
	Stale      bool
	Entries    []labLiveEntry
}

type labLiveWidget struct {
	widgetBase   `yaml:",inline"`
	Key          string   `yaml:"id"`
	CollectorURL string   `yaml:"collector-url"`
	Sessions     []string `yaml:"sessions"`
	Logs         []string `yaml:"logs"`
	Lines        int      `yaml:"lines"`
	Expanded     int      `yaml:"expanded-lines"`

	groups []labLiveGroup
}

func (w *labLiveWidget) defaultLabKey() string { return "live" }
func (w *labLiveWidget) getLabKey() string     { return w.Key }
func (w *labLiveWidget) setLabKey(k string)    { w.Key = k }

func (w *labLiveWidget) initialize() error {
	w.withTitle("实时输出").withCacheDuration(2 * time.Second)
	if w.CollectorURL == "" {
		w.CollectorURL = labCollectorBaseURL
	}
	if w.Lines <= 0 {
		w.Lines = 4
	}
	if w.Expanded <= 0 {
		w.Expanded = 20
	}
	w.Lines = min(w.Lines, 150)
	w.Expanded = min(max(w.Lines, w.Expanded), 150)
	return nil
}

func (w *labLiveWidget) update(ctx context.Context) {
	defer func() { w.withError(nil).scheduleNextUpdate() }()
	tmux := labLiveGroup{Key: "tmux", Label: "tmux 窗格"}
	logs := labLiveGroup{Key: "logs", Label: "日志"}
	var wg sync.WaitGroup
	wg.Go(func() { w.updateGroup(ctx, &tmux, "sessions", w.Sessions) })
	wg.Go(func() { w.updateGroup(ctx, &logs, "logs", w.Logs) })
	wg.Wait()

	w.groups = nil
	if w.Sessions == nil || len(w.Sessions) > 0 {
		w.groups = append(w.groups, tmux)
	}
	if w.Logs == nil || len(w.Logs) > 0 {
		w.groups = append(w.groups, logs)
	}
}

func (w *labLiveWidget) updateGroup(ctx context.Context, group *labLiveGroup, field string, filter []string) {
	if filter != nil && len(filter) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()
	endpoint := strings.TrimRight(w.CollectorURL, "/") + "/api/" + group.Key
	data, _, err := fetchLabCollectorJSON(ctx, endpoint, 0)
	if err != nil {
		for _, previous := range w.groups {
			if previous.Key == group.Key && previous.Available {
				group.Available, group.Stale = true, true
				group.Entries = append([]labLiveEntry(nil), previous.Entries...)
				for i := range group.Entries {
					group.Entries[i].Status, group.Entries[i].State = "数据延迟", "warn"
				}
				return
			}
		}
		return
	}
	group.Available, group.Stale = data.Get("available").Bool(), data.Get("stale").Bool()

	// Collect selections in YAML order when filtered, otherwise collector order.
	var nodes []gjson.Result
	nameField := "name"
	if group.Key == "tmux" {
		nameField = "session_name"
	}
	if filter == nil {
		nodes = data.Get(field).Array()
	} else {
		byName := make(map[string]gjson.Result)
		for _, node := range data.Get(field).Array() {
			byName[node.Get(nameField).String()] = node
		}
		for i, name := range filter {
			if slices.Contains(filter[:i], name) {
				continue
			}
			node, ok := byName[name]
			if !ok {
				continue
			}
			nodes = append(nodes, node)
		}
	}

	group.Entries = make([]labLiveEntry, len(nodes))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, node := range nodes {
		wg.Go(func() {
			entry := readLabLiveEntry(node, group.Key, group.Stale)
			tail := node
			if group.Key == "tmux" {
				tail = node.Get("pane")
			}
			lines := labLiveLines(tail)
			mayHaveOlder := group.Key == "logs" && (len(tail.Get("tail").Array()) >= 20 || w.Expanded > 20) ||
				int(tail.Get("line_count").Int()) > len(lines)
			if tail.Exists() && mayHaveOlder && len(lines) < w.Expanded && entry.Name != "" && entry.Name != "." && entry.Name != ".." {
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
					moreURL := endpoint + "/" + url.PathEscape(entry.Name) + "/tail?lines=" + strconv.Itoa(w.Expanded)
					more, _, err := fetchLabCollectorJSON(ctx, moreURL, 0)
					if err == nil && more.Get("available").Type != gjson.False {
						if extended := labLiveLines(more); len(extended) >= len(lines) {
							lines = extended
						}
					}
				case <-ctx.Done():
				}
			}
			entry.Output = strings.Join(lines[max(0, len(lines)-w.Expanded):], "\n")
			entry.Preview = strings.Join(lines[max(0, len(lines)-w.Lines):], "\n")
			group.Entries[i] = entry
		})
	}
	wg.Wait()
}

func readLabLiveEntry(node gjson.Result, kind string, stale bool) labLiveEntry {
	entry := labLiveEntry{Name: node.Get("name").String(), Icon: "scroll-text", Status: "可读", State: "ok"}
	tail := node
	updated := node.Get("modified_at").Int()
	switch strings.ToLower(node.Get("kind").String()) {
	case "agent":
		entry.Description = "代理日志"
	case "agy":
		entry.Description = "Antigravity 日志"
	case "training":
		entry.Description = "训练日志"
	case "job", "nohup":
		entry.Description = "任务日志"
	}
	if kind == "tmux" {
		entry.Name = node.Get("session_name").String()
		entry.Icon = "square-terminal"
		entry.Description, _ = lookupTmuxRole(entry.Name)
		tail = node.Get("pane")
		updated = tail.Get("captured_at").Int()
		if node.Get("attached").Int() > 0 {
			entry.Status = "已连接"
		} else {
			entry.Status, entry.State = "未连接", "idle"
		}
		if !tail.Exists() {
			entry.Status, entry.State = "无窗格快照", "idle"
		}
	} else if !node.Get("available").Bool() {
		entry.Status, entry.State = "日志不可用", "idle"
	} else if updated > 0 && time.Now().Unix()-updated <= 30 {
		entry.Status = "刚有写入"
	}
	if stale || tail.Get("stale").Bool() {
		entry.Status, entry.State = "数据延迟", "warn"
	}
	if updated > 0 {
		entry.Time = formatRelativeTimeCN(updated)
	}
	if percent := tail.Get("progress.percent"); percent.Type == gjson.Number {
		entry.Progress = &labLiveProgress{
			Percent: clampPct(percent.Float()),
			Raw:     stripANSI(tail.Get("progress.raw").String()),
		}
	}
	return entry
}

func labLiveLines(tail gjson.Result) []string {
	result := tail.Get("tail").Array()
	lines := make([]string, 0, len(result))
	for _, line := range result {
		lines = append(lines, stripANSI(line.String()))
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func buildLiveSummary(groups []labLiveGroup) template.HTML {
	var tmuxCnt, logCnt, total int
	for _, g := range groups {
		for _, e := range g.Entries {
			if e.Progress != nil {
				return template.HTML(fmt.Sprintf("%s %s", template.HTMLEscapeString(e.Name), labSummarySpan("lab-text-ok", fmt.Sprintf("%.0f%%", e.Progress.Percent))))
			}
		}
		if g.Key == "tmux" {
			tmuxCnt += len(g.Entries)
		} else {
			logCnt += len(g.Entries)
		}
		total += len(g.Entries)
	}
	if total == 0 {
		return "暂无输出"
	}
	if tmuxCnt > 0 && logCnt > 0 {
		return template.HTML(fmt.Sprintf("%d 窗格 · %d 日志", tmuxCnt, logCnt))
	}
	return template.HTML(fmt.Sprintf("%d 项输出", total))
}

func (w *labLiveWidget) Render() template.HTML {
	return executeTemplateIsolated(labLiveTemplate, struct {
		labViewHeader
		Groups []labLiveGroup
	}{
		labViewHeader: labViewHeader{
			widgetBase: &w.widgetBase,
			HeaderIcon: renderLabIcon("square-terminal", "lab-icon-title"),
			WidgetKey:  w.Key,
			Summary:    buildLiveSummary(w.groups),
		},
		Groups: w.groups,
	})
}
