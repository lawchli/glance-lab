package glance

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLabThemeRegistryResolveAndHotReload(t *testing.T) {
	tmp := t.TempDir()
	themesDir := filepath.Join(tmp, "themes")
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	manifest := `[
		{"slug": "high-contrast", "name": "高对比度纯黑", "group": "高对比", "scheme": "dark", "bg": "#000000", "card": "#0b0b0d", "accent": "#f5f5f7", "desc": "纯黑高对比"},
		{"slug": "tokyo-night", "name": "Tokyo Night", "group": "编辑器", "scheme": "dark", "bg": "#1a1b26", "card": "#24283b", "accent": "#7aa2f7", "desc": "东京之夜"},
		{"slug": "missing-css", "name": "Missing", "group": "编辑器", "scheme": "dark", "bg": "#000000", "card": "#111111", "accent": "#ffffff", "desc": "无文件应跳过"},
		{"slug": "../bad", "name": "Bad", "group": "编辑器", "scheme": "dark", "bg": "#000000", "card": "#111111", "accent": "#ffffff", "desc": "非法 slug"}
	]`
	if err := os.WriteFile(filepath.Join(themesDir, "themes.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themesDir, "high-contrast.css"), []byte(":root{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themesDir, "tokyo-night.css"), []byte(":root{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := newLabThemeRegistry(tmp, "")
	snap := reg.snapshot()
	if snap == nil {
		t.Fatal("expected non-nil snapshot")
	}
	if len(snap.Themes) != 2 {
		t.Fatalf("expected 2 valid themes (high-contrast + tokyo-night), got %d", len(snap.Themes))
	}
	if _, ok := snap.BySlug["missing-css"]; ok {
		t.Fatal("theme without CSS file should be skipped")
	}
	if _, ok := snap.BySlug["../bad"]; ok {
		t.Fatal("invalid slug should be rejected")
	}

	// Default request resolves to high-contrast
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	got, _ := reg.resolveForRequest(req)
	if got.Slug != "high-contrast" || !strings.HasPrefix(got.CSSURL, "/assets/themes/high-contrast.css?v=") {
		t.Fatalf("expected high-contrast default theme with CSSURL, got %+v", got)
	}

	// Legacy "default" cookie automatically falls back to high-contrast
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: labThemeCookieName, Value: "default"})
	got, _ = reg.resolveForRequest(req)
	if got.Slug != "high-contrast" {
		t.Fatalf("expected legacy default cookie to resolve to high-contrast, got %+v", got)
	}

	// Query param ?theme= overrides cookie
	req = httptest.NewRequest(http.MethodGet, "/?theme=tokyo-night", nil)
	req.AddCookie(&http.Cookie{Name: labThemeCookieName, Value: "high-contrast"})
	got, _ = reg.resolveForRequest(req)
	if got.Slug != "tokyo-night" || !strings.HasPrefix(got.CSSURL, "/assets/themes/tokyo-night.css?v=") {
		t.Fatalf("expected tokyo-night from query param, got %+v", got)
	}

	// Cookie fallback when no query param
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: labThemeCookieName, Value: "tokyo-night"})
	got, _ = reg.resolveForRequest(req)
	if got.Slug != "tokyo-night" {
		t.Fatalf("expected tokyo-night from cookie, got %+v", got)
	}

	// Invalid query param falls back to cookie
	req = httptest.NewRequest(http.MethodGet, "/?theme=nonexistent", nil)
	req.AddCookie(&http.Cookie{Name: labThemeCookieName, Value: "tokyo-night"})
	got, _ = reg.resolveForRequest(req)
	if got.Slug != "tokyo-night" {
		t.Fatalf("expected cookie fallback for unknown query theme, got %+v", got)
	}
}

func TestResolveAssetsDir(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	assetsDir := filepath.Join(tmp, "assets")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "glance.yml")

	// When CWD doesn't contain "assets", resolveAssetsDir finds sibling assets/ next to config/
	origWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origWd)
	otherDir := t.TempDir()
	if err := os.Chdir(otherDir); err != nil {
		t.Fatal(err)
	}

	resolved := resolveAssetsDir("assets", cfgPath)
	if resolved != assetsDir {
		t.Fatalf("expected %s, got %s", assetsDir, resolved)
	}
}

func TestRepoThemesManifestIncludesHighContrast(t *testing.T) {
	assetsDir := filepath.Join("..", "..", "extras")
	reg := newLabThemeRegistry(assetsDir, "")
	snap := reg.snapshot()
	if snap == nil {
		t.Fatal("expected repo theme snapshot")
	}
	hc, ok := snap.BySlug["high-contrast"]
	if !ok {
		t.Fatal("missing high-contrast theme in repo themes.json")
	}
	if hc.Name != "高对比度纯黑" || hc.Scheme != "dark" || hc.Bg != "#000000" || hc.CSSURL == "" {
		t.Fatalf("unexpected high-contrast metadata: %+v", hc)
	}
	if _, hasDefault := snap.BySlug["default"]; hasDefault {
		t.Fatal("legacy default theme should be removed from repo themes.json")
	}
	if len(snap.Themes) == 0 || snap.Themes[0].Slug != "high-contrast" {
		t.Fatalf("expected high-contrast as first theme, got %+v", snap.Themes)
	}
	if len(snap.Themes) < 12 {
		t.Fatalf("expected at least 12 themes, got %d", len(snap.Themes))
	}
}
