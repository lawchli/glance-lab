package glance

import (
	"fmt"
	"html/template"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
)

var (
	labIconsOnce sync.Once
	labIconInner map[string]string
)

// Subtle, monochrome, uniform-stroke geometric marks for the three AI agents
// plus fallback aliases so all icons share one 24x24 / 1.75px currentColor system.
var labBrandIconInner = map[string]string{
	// Minimalist 6-ray starburst mark for Claude Code
	"brand-claude": `<path d="M12 3.5v17"/><path d="M4.6 7.8l14.8 8.4"/><path d="M19.4 7.8L4.6 16.2"/>`,
	// Minimalist hexagonal knot mark for Codex / OpenAI
	"brand-codex": `<polygon points="12 3 19.8 7.5 19.8 16.5 12 21 4.2 16.5 4.2 7.5"/><circle cx="12" cy="12" r="2.8"/><path d="M12 3v6.2"/><path d="M19.8 16.5l-5.3-3.1"/><path d="M4.2 16.5l5.3-3.1"/>`,
	// Minimalist 4-point Gemini / Antigravity star mark for agy
	"brand-agy": `<path d="M12 3c.6 5.1 3.9 8.4 9 9-5.1.6-8.4 3.9-9 9-.6-5.1-3.9-8.4-9-9 5.1-.6 8.4-3.9 9-9Z"/>`,
}

// Aliases map legacy/convenience names (including old lab-services icon names)
// onto the embedded Lucide icon set.
var labIconAliases = map[string]string{
	"dashboard":                 "layout-dashboard",
	"mdi:monitor-dashboard":     "layout-dashboard",
	"grid":                      "layout-grid",
	"results":                   "layout-grid",
	"mdi:view-grid-outline":     "layout-grid",
	"scan":                      "box",
	"cube":                      "box",
	"mdi:cube-scan":             "box",
	"report":                    "file-text",
	"reports":                   "file-text",
	"mdi:file-document-outline": "file-text",
	"axis":                      "compass",
	"3d":                        "compass",
	"viser":                     "compass",
	"mdi:axis-arrow":            "compass",
	"chart":                     "trending-up",
	"tensorboard":               "trending-up",
	"si:tensorflow":             "trending-up",
	"brain":                     "cpu",
	"neuron":                    "cpu",
	"mdi:brain":                 "cpu",
	"vram":                      "memory-stick",
	"memory":                    "memory-stick",
	"mem":                       "memory-stick",
	"ram":                       "memory-stick",
	"power":                     "zap",
	"temp":                      "thermometer",
	"temperature":               "thermometer",
	"clock":                     "audio-waveform",
	"freq":                      "audio-waveform",
	"util":                      "activity",
	"load":                      "gauge",
	"disk":                      "hard-drive",
	"cores":                     "grid-3x3",
	"usage":                     "coins",
	"quota":                     "coins",
	"tmux":                      "square-terminal",
	"experiments":               "flask-conical",
	"agents":                    "bot",
	"services":                  "layout-grid",
	"docker":                    "box",
	"container":                 "box",
	"settings":                  "sliders-horizontal",
	"bar":                       "chart-column",
	"graph":                     "chart-area",
	"text":                      "type",
	"heatmap":                   "grid-3x3",
	"compact":                   "list",
	"detailed":                  "rows-3",
	"default":                   "layout-dashboard",
	"claude":                    "brand-claude",
	"codex":                     "brand-codex",
	"agy":                       "brand-agy",
	"gemini":                    "brand-agy",
}

func extractSVGInner(raw string) string {
	start := strings.Index(raw, ">")
	end := strings.LastIndex(raw, "</svg>")
	if start == -1 || end == -1 || end <= start {
		return ""
	}
	inner := strings.TrimSpace(raw[start+1 : end])
	// Collapse redundant whitespace between SVG elements for compact HTML output
	lines := strings.Split(inner, "\n")
	var b strings.Builder
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t != "" {
			b.WriteString(t)
		}
	}
	return b.String()
}

func loadLabIcons() {
	labIconsOnce.Do(func() {
		icons := make(map[string]string, 64)
		for k, v := range labBrandIconInner {
			icons[k] = v
		}
		entries, err := fs.ReadDir(staticFS, "icons/lucide")
		if err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".svg") {
					continue
				}
				data, err := fs.ReadFile(staticFS, "icons/lucide/"+e.Name())
				if err != nil {
					continue
				}
				inner := extractSVGInner(string(data))
				if inner == "" {
					continue
				}
				name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
				icons[name] = inner
			}
		}
		labIconInner = icons
	})
}

func resolveLabIconInner(name string) string {
	loadLabIcons()
	key := strings.ToLower(strings.TrimSpace(name))
	if inner, ok := labIconInner[key]; ok {
		return inner
	}
	if alias, ok := labIconAliases[key]; ok {
		if inner, ok2 := labIconInner[alias]; ok2 {
			return inner
		}
	}
	if fallback, ok := labIconInner["globe"]; ok {
		return fallback
	}
	return `<circle cx="12" cy="12" r="9"/>`
}

// renderLabIcon renders a Lucide or monochrome brand inline SVG with uniform stroke
// and currentColor inheritance. Optional extra CSS classes can be passed.
func renderLabIcon(name string, extraClass ...string) template.HTML {
	inner := resolveLabIconInner(name)
	cls := "lab-icon"
	for _, c := range extraClass {
		c = strings.TrimSpace(c)
		if c != "" {
			cls += " " + c
		}
	}
	return template.HTML(fmt.Sprintf(
		`<svg class="%s" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">%s</svg>`,
		cls,
		inner,
	))
}

func labAgentIconName(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "claude", "claude-code":
		return "brand-claude"
	case "codex", "openai":
		return "brand-codex"
	case "agy", "gemini", "antigravity":
		return "brand-agy"
	default:
		return "bot"
	}
}

func labWidgetDefaultIcon(widgetType string) string {
	switch widgetType {
	case "lab-gpu":
		return "gpu"
	case "lab-system", "lab-cpu":
		return "cpu"
	case "lab-memory":
		return "memory-stick"
	case "lab-disks":
		return "hard-drive"
	case "lab-agents":
		return "bot"
	case "lab-usage":
		return "coins"
	case "lab-tmux":
		return "square-terminal"
	case "lab-services":
		return "layout-grid"
	case "lab-docker":
		return "box"
	case "lab-tensorboard":
		return "trending-up"
	case "lab-metric":
		return "gauge"
	default:
		return ""
	}
}
