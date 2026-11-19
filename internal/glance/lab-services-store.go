package glance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	labServicesMaxBodyBytes = 128 * 1024
	labServicesMaxGroups    = 20
	labServicesMaxItems     = 100
)

var (
	labServicePortPathRe = regexp.MustCompile(`^:?(\d{1,5})(/[^\s]*)?$`)
	labServiceIconNameRe = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,40}$`)
)

type labSavedService struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url"`
	Icon        string `json:"icon,omitempty"`
	Optional    bool   `json:"optional,omitempty"`
	SameTab     bool   `json:"same_tab,omitempty"`
}

type labSavedServiceGroup struct {
	Title    string            `json:"title"`
	Services []labSavedService `json:"services"`
}

type labSavedServicesDoc struct {
	UpdatedAt int64                  `json:"updated_at"`
	Groups    []labSavedServiceGroup `json:"groups"`
}

type labServiceIconOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

var labServiceEditorIcons = []labServiceIconOption{
	{Value: "layout-dashboard", Label: "仪表盘"},
	{Value: "layout-grid", Label: "网格"},
	{Value: "box", Label: "三维 / 模型"},
	{Value: "file-text", Label: "文档 / 报告"},
	{Value: "compass", Label: "点云 / 导航"},
	{Value: "trending-up", Label: "曲线"},
	{Value: "cpu", Label: "神经元 / 算力"},
	{Value: "server", Label: "服务"},
	{Value: "terminal", Label: "终端"},
	{Value: "database", Label: "数据"},
	{Value: "globe", Label: "网页"},
	{Value: "activity", Label: "监控"},
}

func resolveLabServicesPath(configPath string) string {
	// GLANCE_LAB_SERVICES_FILE overrides where services edited in the page are saved.
	if p := strings.TrimSpace(os.Getenv("GLANCE_LAB_SERVICES_FILE")); p != "" {
		return p
	}
	if configPath == "" {
		return ""
	}
	absCfg, err := filepath.Abs(configPath)
	if err != nil {
		return ""
	}
	dir := filepath.Dir(absCfg)
	if filepath.Base(dir) == "config" {
		dir = filepath.Dir(dir)
	}
	return filepath.Join(dir, "var", "services.json")
}

func cleanSingleLineText(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", " ")
	raw = strings.ReplaceAll(raw, "\n", " ")
	raw = strings.ReplaceAll(raw, "\r", " ")
	return strings.TrimSpace(raw)
}

func normalizeLabServiceURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("端口或地址不能为空")
	}
	if len(raw) > 512 || strings.ContainsAny(raw, " \t\r\n") {
		return "", errors.New("地址格式无效")
	}

	if m := labServicePortPathRe.FindStringSubmatch(raw); len(m) > 0 {
		portNum, err := strconv.Atoi(m[1])
		if err != nil || portNum < 1 || portNum > 65535 {
			return "", fmt.Errorf("端口号无效：%s", m[1])
		}
		pathPart := m[2]
		if pathPart == "" {
			pathPart = "/"
		}
		return fmt.Sprintf("http://localhost:%d%s", portNum, pathPart), nil
	}

	candidate := raw
	if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("地址无法解析：%s", raw)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("仅支持 http:// 或 https:// 地址")
	}
	if p := parsed.Port(); p != "" {
		portNum, err := strconv.Atoi(p)
		if err != nil || portNum < 1 || portNum > 65535 {
			return "", fmt.Errorf("端口号无效：%s", p)
		}
	}
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return parsed.String(), nil
}

func sanitizeLabServiceGroups(groups []labSavedServiceGroup) ([]labSavedServiceGroup, error) {
	if len(groups) > labServicesMaxGroups {
		return nil, fmt.Errorf("分组数量不能超过 %d", labServicesMaxGroups)
	}
	out := make([]labSavedServiceGroup, 0, len(groups))
	total := 0

	for _, g := range groups {
		gTitle := cleanSingleLineText(g.Title)
		if utf8.RuneCountInString(gTitle) > 60 {
			return nil, fmt.Errorf("分组名过长（最多 60 字）：%s", gTitle)
		}
		items := make([]labSavedService, 0, len(g.Services))
		for _, svc := range g.Services {
			total++
			if total > labServicesMaxItems {
				return nil, fmt.Errorf("服务总数不能超过 %d", labServicesMaxItems)
			}
			title := cleanSingleLineText(svc.Title)
			if title == "" {
				return nil, errors.New("服务名称不能为空")
			}
			if utf8.RuneCountInString(title) > 60 {
				return nil, fmt.Errorf("服务名称过长（最多 60 字）：%s", title)
			}
			desc := cleanSingleLineText(svc.Description)
			if utf8.RuneCountInString(desc) > 100 {
				return nil, fmt.Errorf("服务说明过长（最多 100 字）：%s", title)
			}
			normURL, err := normalizeLabServiceURL(svc.URL)
			if err != nil {
				return nil, fmt.Errorf("%s：%w", title, err)
			}
			icon := strings.TrimSpace(svc.Icon)
			if icon == "" || !labServiceIconNameRe.MatchString(icon) {
				icon = "layout-grid"
			}
			items = append(items, labSavedService{
				Title:       title,
				Description: desc,
				URL:         normURL,
				Icon:        icon,
				Optional:    svc.Optional,
				SameTab:     svc.SameTab,
			})
		}
		if len(items) > 0 {
			out = append(out, labSavedServiceGroup{
				Title:    gTitle,
				Services: items,
			})
		}
	}

	if len(out) == 0 {
		return nil, errors.New("请至少保留一个服务")
	}
	return out, nil
}

func labServiceGroupsToSaved(groups []labServiceGroup) []labSavedServiceGroup {
	out := make([]labSavedServiceGroup, 0, len(groups))
	for _, g := range groups {
		items := make([]labSavedService, 0, len(g.Services))
		for _, svc := range g.Services {
			icon := svc.Icon
			if icon == "" {
				icon = "layout-grid"
			}
			items = append(items, labSavedService{
				Title:       svc.Title,
				Description: svc.Description,
				URL:         svc.URL,
				Icon:        icon,
				Optional:    svc.Optional,
				SameTab:     svc.SameTab,
			})
		}
		out = append(out, labSavedServiceGroup{
			Title:    g.Title,
			Services: items,
		})
	}
	return out
}

func savedToLabServiceGroups(saved []labSavedServiceGroup) []labServiceGroup {
	out := make([]labServiceGroup, 0, len(saved))
	for _, g := range saved {
		items := make([]labServiceItem, 0, len(g.Services))
		for _, svc := range g.Services {
			item := labServiceItem{
				Title:       svc.Title,
				Description: svc.Description,
				URL:         svc.URL,
				Icon:        svc.Icon,
				Optional:    svc.Optional,
				SameTab:     svc.SameTab,
			}
			enrichLabServiceItem(&item)
			items = append(items, item)
		}
		out = append(out, labServiceGroup{
			Title:    g.Title,
			Services: items,
		})
	}
	return out
}

func cloneLabServiceGroups(groups []labServiceGroup) []labServiceGroup {
	out := make([]labServiceGroup, len(groups))
	for i, g := range groups {
		items := make([]labServiceItem, len(g.Services))
		copy(items, g.Services)
		out[i] = labServiceGroup{
			Title:    g.Title,
			Services: items,
		}
	}
	return out
}

func readLabServicesStore(path string) (*labSavedServicesDoc, bool, error) {
	if path == "" {
		return nil, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var doc labSavedServicesDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, false, err
	}
	clean, err := sanitizeLabServiceGroups(doc.Groups)
	if err != nil {
		return nil, false, err
	}
	doc.Groups = clean
	return &doc, true, nil
}

func writeLabServicesStoreAtomic(path string, doc labSavedServicesDoc) error {
	if path == "" {
		return errors.New("services store path is not configured")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".services-*.json.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func deleteLabServicesStore(path string) error {
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (a *application) primaryLabServicesStorePath() string {
	for _, w := range a.widgetByID {
		if sw, ok := w.(*labServicesWidget); ok && sw.storePath != "" {
			return sw.storePath
		}
	}
	if a.Config.servicesFilePath != "" {
		return a.Config.servicesFilePath
	}
	return filepath.Join("var", "services.json")
}

func (a *application) firstLabServicesWidget() (*labServicesWidget, *page) {
	for id, w := range a.widgetByID {
		if sw, ok := w.(*labServicesWidget); ok {
			return sw, a.widgetPageByID[id]
		}
	}
	return nil, nil
}

func writeJSONResponse(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (a *application) handleLabServicesRequest(w http.ResponseWriter, r *http.Request) {
	if a.handleUnauthorizedResponse(w, r, showUnauthorizedJSON) {
		return
	}

	sw, _ := a.firstLabServicesWidget()
	storePath := a.primaryLabServicesStorePath()

	switch r.Method {
	case http.MethodGet:
		var groups, defaultGroups []labSavedServiceGroup
		customized := false
		if sw != nil {
			sw.mu.Lock()
			groups = labServiceGroupsToSaved(sw.Groups)
			defaultGroups = labServiceGroupsToSaved(sw.defaultGroups)
			sw.mu.Unlock()
		}
		if doc, ok, err := readLabServicesStore(storePath); err == nil && ok {
			groups = doc.Groups
			customized = true
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"groups":         groups,
			"default_groups": defaultGroups,
			"customized":     customized,
			"icons":          labServiceEditorIcons,
		})

	case http.MethodPut:
		r.Body = http.MaxBytesReader(w, r.Body, labServicesMaxBodyBytes)
		var req struct {
			Reset  bool                   `json:"reset"`
			Groups []labSavedServiceGroup `json:"groups"`
		}
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "请求格式无效"})
			return
		}

		var resultGroups []labSavedServiceGroup
		customized := false

		if req.Reset {
			if err := deleteLabServicesStore(storePath); err != nil {
				writeJSONResponse(w, http.StatusInternalServerError, map[string]any{"error": "恢复默认失败"})
				return
			}
			for id, widget := range a.widgetByID {
				item, ok := widget.(*labServicesWidget)
				if !ok {
					continue
				}
				pg := a.widgetPageByID[id]
				if pg != nil {
					pg.mu.Lock()
				}
				item.syncFromStoreOrDefault()
				item.update(r.Context())
				if resultGroups == nil {
					item.mu.Lock()
					resultGroups = labServiceGroupsToSaved(item.Groups)
					item.mu.Unlock()
				}
				if pg != nil {
					pg.mu.Unlock()
				}
			}
			if resultGroups == nil && sw != nil {
				sw.mu.Lock()
				resultGroups = labServiceGroupsToSaved(sw.defaultGroups)
				sw.mu.Unlock()
			}
		} else {
			clean, err := sanitizeLabServiceGroups(req.Groups)
			if err != nil {
				writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			doc := labSavedServicesDoc{
				UpdatedAt: time.Now().Unix(),
				Groups:    clean,
			}
			if err := writeLabServicesStoreAtomic(storePath, doc); err != nil {
				writeJSONResponse(w, http.StatusInternalServerError, map[string]any{"error": "保存服务配置失败"})
				return
			}
			customized = true
			resultGroups = clean
			for id, widget := range a.widgetByID {
				item, ok := widget.(*labServicesWidget)
				if !ok {
					continue
				}
				pg := a.widgetPageByID[id]
				if pg != nil {
					pg.mu.Lock()
				}
				item.syncFromStoreOrDefault()
				item.update(r.Context())
				if pg != nil {
					pg.mu.Unlock()
				}
			}
		}

		writeJSONResponse(w, http.StatusOK, map[string]any{
			"ok":         true,
			"groups":     resultGroups,
			"customized": customized,
		})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
