package glance

import (
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const labThemeCookieName = "lab_theme"

var labThemeSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

type labThemeInfo struct {
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Group  string `json:"group"`
	Scheme string `json:"scheme"` // "dark" or "light"
	Bg     string `json:"bg"`
	Card   string `json:"card"`
	Accent string `json:"accent"`
	Desc   string `json:"desc"`
	CSSURL string `json:"cssUrl,omitempty"`
}

type labThemeGroup struct {
	Name   string
	Themes []labThemeInfo
}

type labThemeSnapshot struct {
	Themes []labThemeInfo
	BySlug map[string]labThemeInfo
	Groups []labThemeGroup
	JSON   template.JS
}

type labThemeRegistry struct {
	mu          sync.RWMutex
	assetsDir   string
	baseURL     string
	lastSig     string
	cached      *labThemeSnapshot
	defaultItem labThemeInfo
}

func defaultLabThemeInfo() labThemeInfo {
	return labThemeInfo{
		Slug:   "high-contrast",
		Name:   "高对比度纯黑",
		Group:  "高对比",
		Scheme: "dark",
		Bg:     "#000000",
		Card:   "#0b0b0d",
		Accent: "#f5f5f7",
		Desc:   "Unslop 纯黑高对比，WCAG AAA 级清晰层次",
	}
}

func newLabThemeRegistry(assetsDir, baseURL string) *labThemeRegistry {
	reg := &labThemeRegistry{
		assetsDir:   assetsDir,
		baseURL:     strings.TrimRight(baseURL, "/"),
		defaultItem: defaultLabThemeInfo(),
	}
	// Warm initial load
	if snap := reg.snapshot(); snap != nil {
		if hc, ok := snap.BySlug["high-contrast"]; ok {
			reg.defaultItem = hc
		} else if len(snap.Themes) > 0 {
			reg.defaultItem = snap.Themes[0]
		}
	}
	return reg
}

func (r *labThemeRegistry) snapshot() *labThemeSnapshot {
	if r == nil || r.assetsDir == "" {
		return nil
	}

	themesDir := filepath.Join(r.assetsDir, "themes")
	manifestPath := filepath.Join(themesDir, "themes.json")

	manifestStat, err := os.Stat(manifestPath)
	if err != nil {
		return nil
	}

	// Build a lightweight signature from manifest mtime + CSS file mtimes in themes/
	sigBuilder := strings.Builder{}
	sigBuilder.WriteString(strconv.FormatInt(manifestStat.ModTime().UnixNano(), 10))
	if entries, err := os.ReadDir(themesDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".css") {
				continue
			}
			if info, err := entry.Info(); err == nil {
				sigBuilder.WriteByte('|')
				sigBuilder.WriteString(entry.Name())
				sigBuilder.WriteByte(':')
				sigBuilder.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 10))
			}
		}
	}
	sig := sigBuilder.String()

	r.mu.RLock()
	if r.cached != nil && r.lastSig == sig {
		snap := r.cached
		r.mu.RUnlock()
		return snap
	}
	r.mu.RUnlock()

	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		log.Printf("lab-themes: failed reading %s: %v", manifestPath, err)
		return nil
	}

	var parsed []labThemeInfo
	if err := json.Unmarshal(raw, &parsed); err != nil {
		log.Printf("lab-themes: failed parsing %s: %v", manifestPath, err)
		return nil
	}

	snap := r.buildSnapshot(themesDir, parsed)

	r.mu.Lock()
	r.lastSig = sig
	r.cached = snap
	r.mu.Unlock()

	return snap
}

func (r *labThemeRegistry) buildSnapshot(themesDir string, items []labThemeInfo) *labThemeSnapshot {
	themes := make([]labThemeInfo, 0, len(items)+1)
	bySlug := make(map[string]labThemeInfo, len(items)+1)
	seen := make(map[string]bool, len(items)+1)

	addTheme := func(item labThemeInfo) {
		slug := strings.TrimSpace(strings.ToLower(item.Slug))
		if !labThemeSlugPattern.MatchString(slug) || seen[slug] {
			return
		}
		item.Slug = slug
		if item.Name == "" {
			item.Name = slug
		}
		if item.Group == "" {
			item.Group = "主题"
		}
		if item.Scheme != "light" {
			item.Scheme = "dark"
		}
		if item.Bg == "" {
			if item.Scheme == "light" {
				item.Bg = "#f5f7fa"
			} else {
				item.Bg = "#11131a"
			}
		}
		if item.Card == "" {
			item.Card = item.Bg
		}
		if item.Accent == "" {
			item.Accent = "#4cc38a"
		}

		cssPath := filepath.Join(themesDir, slug+".css")
		stat, err := os.Stat(cssPath)
		if err != nil || stat.IsDir() {
			// Skip manifest entries whose CSS file doesn't exist yet
			return
		}
		item.CSSURL = r.baseURL + "/assets/themes/" + slug + ".css?v=" + strconv.FormatInt(stat.ModTime().Unix(), 10)

		seen[slug] = true
		themes = append(themes, item)
		bySlug[slug] = item
	}

	for _, it := range items {
		addTheme(it)
	}

	groupOrder := make([]string, 0, 6)
	groupMap := make(map[string][]labThemeInfo, 6)
	for _, t := range themes {
		if _, ok := groupMap[t.Group]; !ok {
			groupOrder = append(groupOrder, t.Group)
		}
		groupMap[t.Group] = append(groupMap[t.Group], t)
	}
	groups := make([]labThemeGroup, 0, len(groupOrder))
	for _, gName := range groupOrder {
		groups = append(groups, labThemeGroup{
			Name:   gName,
			Themes: groupMap[gName],
		})
	}

	jsonBytes, _ := json.Marshal(themes)

	return &labThemeSnapshot{
		Themes: themes,
		BySlug: bySlug,
		Groups: groups,
		JSON:   template.JS(jsonBytes),
	}
}

func (r *labThemeRegistry) resolveForRequest(req *http.Request) (labThemeInfo, *labThemeSnapshot) {
	snap := r.snapshot()
	if snap == nil {
		return r.defaultItem, nil
	}

	// Priority 1: ?theme=<slug> query parameter (preview)
	if qSlug := strings.TrimSpace(strings.ToLower(req.URL.Query().Get("theme"))); qSlug != "" {
		if t, ok := snap.BySlug[qSlug]; ok {
			return t, snap
		}
	}

	// Priority 2: lab_theme cookie (synced with localStorage to eliminate first-paint flash)
	if c, err := req.Cookie(labThemeCookieName); err == nil {
		if cSlug := strings.TrimSpace(strings.ToLower(c.Value)); cSlug != "" {
			if t, ok := snap.BySlug[cSlug]; ok {
				return t, snap
			}
		}
	}

	if hc, ok := snap.BySlug["high-contrast"]; ok {
		return hc, snap
	}
	if len(snap.Themes) > 0 {
		return snap.Themes[0], snap
	}
	return r.defaultItem, snap
}

// resolveAssetsDir resolves a configured server.assets-path robustly relative to
// CWD, the config file's directory, or its parent directory (repo root).
func resolveAssetsDir(assetsPath, configPath string) string {
	if assetsPath == "" || filepath.IsAbs(assetsPath) {
		return assetsPath
	}

	if stat, err := os.Stat(assetsPath); err == nil && stat.IsDir() {
		return assetsPath
	}

	if configPath != "" {
		if absCfg, err := filepath.Abs(configPath); err == nil {
			cfgDir := filepath.Dir(absCfg)
			candidates := []string{
				filepath.Join(cfgDir, assetsPath),
				filepath.Join(filepath.Dir(cfgDir), assetsPath),
			}
			for _, c := range candidates {
				if stat, err := os.Stat(c); err == nil && stat.IsDir() {
					return c
				}
			}
		}
	}

	return assetsPath
}

func labAssetsHandler(assetsDir string) http.Handler {
	fs := http.FileServer(http.Dir(assetsDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "themes/") {
			w.Header().Set("Cache-Control", "no-cache")
		} else if strings.HasPrefix(r.URL.Path, "fonts/") {
			w.Header().Set("Cache-Control", "public, max-age=86400")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=7200")
		}
		fs.ServeHTTP(w, r)
	})
}
