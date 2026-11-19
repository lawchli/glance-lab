package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	Listen               string           `json:"listen"`
	AllowedOrigins       []string         `json:"allowed_origins"`
	SampleSeconds        int              `json:"sample_seconds"`
	HistorySeconds       int              `json:"history_seconds"`
	MetadataSeconds      int              `json:"metadata_seconds"`
	ProcRoot             string           `json:"proc_root"`
	HwmonRoot            string           `json:"hwmon_root"`
	DiskPaths            []string         `json:"disk_paths"`
	NvidiaSMI            string           `json:"nvidia_smi"`
	TmuxSnapshot         string           `json:"tmux_snapshot"`
	TmuxPanesDir         string           `json:"tmux_panes_dir"`
	TailLines            int              `json:"tail_lines"`
	Logs                 []LogConfig      `json:"logs"`
	UsageSnapshot        string           `json:"usage_snapshot"`
	UsageStaleSeconds    int              `json:"usage_stale_seconds"`
	TmuxStaleSeconds     int              `json:"tmux_stale_seconds"`
	ClaudeRoot           string           `json:"claude_root"`
	CodexRoot            string           `json:"codex_root"`
	AgyRoot              string           `json:"agy_root"`
	SessionLimit         int              `json:"session_limit"`
	SessionRecentSeconds int              `json:"session_recent_seconds"`
	TensorboardRoot      string           `json:"tensorboard_root"`
	Training             []TrainingConfig `json:"training"`
	ExperimentsURL       string           `json:"experiments_url"`
	ExperimentsSeconds   int              `json:"experiments_seconds"`
}

func defaults() Config {
	return Config{
		Listen: "127.0.0.1:8002", AllowedOrigins: []string{}, SampleSeconds: 2, HistorySeconds: 3600, MetadataSeconds: 10,
		ProcRoot: "/proc", HwmonRoot: "/sys/class/hwmon", DiskPaths: []string{"/"},
		TmuxSnapshot: "~/.local/state/glance-lab/tmux-snapshot.tsv", TmuxStaleSeconds: 60, UsageStaleSeconds: 900, TailLines: 20,
		ClaudeRoot: "~/.claude/projects", CodexRoot: "~/.codex/sessions", AgyRoot: "~/.gemini/antigravity-cli/conversations",
		SessionLimit: 100, SessionRecentSeconds: 86400, TensorboardRoot: "~/runs",
		ExperimentsURL: "", ExperimentsSeconds: 10,
	}
}
func loadConfig(path string) (Config, error) {
	c := defaults()
	if path != "" {
		f, e := os.Open(path)
		if e != nil {
			return c, e
		}
		defer f.Close()
		d := json.NewDecoder(io.LimitReader(f, 1<<20))
		d.DisallowUnknownFields()
		if e = d.Decode(&c); e != nil {
			return c, e
		}
		var extra any
		if e = d.Decode(&extra); e != io.EOF {
			return c, errors.New("配置必须只有一个 JSON 对象")
		}
	}
	return c, c.normalize()
}
func (c *Config) normalize() error {
	if c.Listen == "" || c.SampleSeconds < 1 || c.SampleSeconds > 60 || c.HistorySeconds < c.SampleSeconds || c.HistorySeconds > 86400 || c.MetadataSeconds < 1 || c.ExperimentsSeconds < 1 || c.TmuxStaleSeconds < 1 || c.SessionLimit < 1 || c.SessionLimit > 10000 || c.SessionRecentSeconds < 1 {
		return errors.New("配置间隔、历史长度或列表上限无效")
	}
	if c.HistorySeconds/c.SampleSeconds > 10000 {
		return errors.New("历史点数不得超过 10000")
	}
	if c.TailLines < 1 || c.TailLines > maxTailLines {
		return errors.New("tail_lines 必须在 1–150 之间")
	}
	if c.MetadataSeconds > 86400 || c.ExperimentsSeconds > 86400 || c.TmuxStaleSeconds > 86400 || c.SessionRecentSeconds > 31536000 || c.UsageStaleSeconds < 1 || c.UsageStaleSeconds > 86400 {
		return errors.New("配置时间间隔过大")
	}
	if c.ExperimentsURL != "" {
		u, e := url.Parse(c.ExperimentsURL)
		if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return errors.New("experiments_url 必须是无凭据的 HTTP(S) 地址或空字符串")
		}
	}
	paths := []*string{&c.ProcRoot, &c.HwmonRoot, &c.NvidiaSMI, &c.TmuxSnapshot, &c.TmuxPanesDir, &c.UsageSnapshot, &c.ClaudeRoot, &c.CodexRoot, &c.AgyRoot, &c.TensorboardRoot}
	for i := range c.DiskPaths {
		paths = append(paths, &c.DiskPaths[i])
	}
	logNames := map[string]bool{}
	if len(c.Logs) > 100 {
		return errors.New("logs 最多允许 100 项")
	}
	for i := range c.Logs {
		log := &c.Logs[i]
		if log.Name == "" || log.Name == "." || log.Name == ".." || strings.ContainsAny(log.Name, "/\\\r\n") || logNames[log.Name] || (log.Path == "") == (log.Glob == "") {
			return fmt.Errorf("logs[%d] 需要唯一名称和 path 或 glob", i)
		}
		logNames[log.Name] = true
		if _, err := filepath.Match(log.Glob, ""); err != nil {
			return fmt.Errorf("logs[%d].glob 格式无效", i)
		}
		paths = append(paths, &log.Path, &log.Glob)
	}
	trainingNames := map[string]bool{}
	if len(c.Training) > 32 {
		return errors.New("training 最多允许 32 个数据源")
	}
	for i := range c.Training {
		source := &c.Training[i]
		if trainingAdapters[source.Type] == nil || strings.TrimSpace(source.Name) == "" || source.Root == "" || trainingNames[source.Name] {
			return fmt.Errorf("training[%d] 需要支持的类型、唯一名称和根目录", i)
		}
		trainingNames[source.Name] = true
		paths = append(paths, &source.Root)
	}
	for _, p := range paths {
		expanded, err := expandHome(*p)
		if err != nil {
			return err
		}
		*p = expanded
	}
	for _, o := range c.AllowedOrigins {
		u, e := url.Parse(o)
		if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(o, "*\r\n") {
			return fmt.Errorf("CORS 必须列出具体来源")
		}
	}
	return nil
}

func expandHome(path string) (string, error) {
	if !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, path[2:]), nil
}
