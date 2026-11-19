package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type AgentProcess struct {
	PID       int     `json:"pid"`
	Kind      string  `json:"kind"`
	Mode      string  `json:"mode"`
	Model     *string `json:"model"`
	SessionID *string `json:"session_id"`
	CWD       *string `json:"cwd"`
	StartedAt int64   `json:"started_at"`
	Elapsed   int64   `json:"elapsed_seconds"`
}

var safeToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.\[\]:/-]{0,127}$`)
var sessionToken = regexp.MustCompile(`^(cse_[A-Za-z0-9]+|[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12})$`)
var sessionURL = regexp.MustCompile(`/sessions/(cse_[A-Za-z0-9]+)(?:$|[/?#])`)

func agentKind(path string) string {
	switch base := filepath.Base(path); base {
	case "claude", "agy", "codex":
		return base
	}
	dir := filepath.Dir(path)
	if filepath.Base(dir) == "versions" && filepath.Base(filepath.Dir(dir)) == "claude" {
		return "claude"
	}
	return ""
}
func option(args []string, name string) string {
	for i := 1; i < len(args); i++ {
		if strings.HasPrefix(args[i], name+"=") {
			return strings.TrimPrefix(args[i], name+"=")
		}
		if args[i] == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}
func hasFlag(args []string, name string) bool {
	for _, a := range args[1:] {
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}
func identifyAgent(pid int, exe string, args []string, cwd string, start int64, now time.Time) (AgentProcess, bool) {
	if len(args) == 0 {
		return AgentProcess{}, false
	}
	kind := agentKind(args[0])
	if kind == "" {
		kind = agentKind(exe)
	}
	if kind == "" {
		return AgentProcess{}, false
	}
	p := AgentProcess{PID: pid, Kind: kind, Mode: "interactive", StartedAt: start, Elapsed: max(int64(0), now.Unix()-start)}
	if cwd != "" {
		p.CWD = &cwd
	}
	if len(args) > 1 && args[1] == "rc" {
		p.Mode = "rc"
	} else if hasFlag(args, "--print") || hasFlag(args, "-p") {
		p.Mode = "print"
	} else if len(args) > 1 && (args[1] == "exec" || args[1] == "e") {
		p.Mode = "exec"
	}
	model := option(args, "--model")
	if model == "" {
		model = option(args, "-m")
	}
	if safeToken.MatchString(model) {
		p.Model = &model
	}
	id := ""
	if kind == "claude" {
		if m := sessionURL.FindStringSubmatch(option(args, "--sdk-url")); len(m) > 1 {
			id = m[1]
		}
	}
	if id == "" {
		id = option(args, "--session-id")
	}
	if id == "" {
		id = option(args, "--resume")
	}
	if id == "" {
		id = option(args, "--sdk-url")
	}
	if id == "" && kind == "claude" {
		id = option(args, "-r")
	}
	if id == "" && kind == "codex" {
		// Restrict positional lookup to explicit resume subcommands.
		if len(args) > 2 && args[1] == "resume" {
			id = args[2]
		} else if len(args) > 3 && (args[1] == "exec" || args[1] == "e") && args[2] == "resume" {
			id = args[3]
		}
	}
	if m := sessionURL.FindStringSubmatch(id); len(m) > 1 {
		id = m[1]
	}
	if sessionToken.MatchString(id) {
		p.SessionID = &id
	}
	return p, true
}

// comm may contain spaces and parentheses; fields after its final ')' are stable.
func parseProcessStat(s string) (uint64, error) {
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return 0, fmt.Errorf("invalid process stat")
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return 0, fmt.Errorf("short process stat")
	}
	return strconv.ParseUint(f[19], 10, 64)
}
func readLimited(path string, n int64) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}
func scanProcesses(root string, now time.Time) ([]AgentProcess, error) {
	entries, e := os.ReadDir(root)
	if e != nil {
		return nil, e
	}
	stat, e := readText(filepath.Join(root, "stat"))
	if e != nil {
		return nil, e
	}
	_, boot, e := parseStat(stat)
	if e != nil || boot <= 0 {
		return nil, fmt.Errorf("boot time unavailable")
	}
	out := []AgentProcess{}
	for _, entry := range entries {
		pid, e := strconv.Atoi(entry.Name())
		if e != nil || !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		prefix, e := readLimited(filepath.Join(dir, "cmdline"), 512)
		if e != nil || len(prefix) == 0 {
			continue
		}
		arg0 := strings.SplitN(string(prefix), "\x00", 2)[0]
		var exe string
		if agentKind(arg0) == "" {
			exe, _ = os.Readlink(filepath.Join(dir, "exe"))
			if agentKind(exe) == "" {
				continue
			}
		}
		cmdline, e := readLimited(filepath.Join(dir, "cmdline"), 2<<20)
		if e != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		cwd, _ := os.Readlink(filepath.Join(dir, "cwd"))
		stat, e := readText(filepath.Join(dir, "stat"))
		if e != nil {
			continue
		}
		ticks, e := parseProcessStat(stat)
		if e != nil {
			continue
		}
		start := boot + int64(ticks/100)
		if p, ok := identifyAgent(pid, exe, args, cwd, start, now); ok {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

type SessionFile struct {
	Kind         string       `json:"kind"`
	ID           string       `json:"id"`
	ParentID     string       `json:"parent_id,omitempty"`
	ModifiedAt   int64        `json:"modified_at"`
	Size         int64        `json:"size"`
	RecentEvents []AgentEvent `json:"recent_events,omitempty"`
	path         string
}
type SessionSource struct {
	Kind string `json:"kind"`
	Status
}
type AgentSnapshot struct {
	Status
	Processes      []AgentProcess  `json:"processes"`
	Sessions       []SessionFile   `json:"sessions"`
	SessionSources []SessionSource `json:"session_sources"`
}

func validSessionPath(kind, rel string) (string, string, bool) {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	name := parts[len(parts)-1]
	switch kind {
	case "claude":
		if len(parts) == 2 && strings.HasSuffix(name, ".jsonl") {
			return strings.TrimSuffix(name, ".jsonl"), "", true
		}
		if len(parts) == 4 && parts[2] == "subagents" && strings.HasPrefix(name, "agent-") && strings.HasSuffix(name, ".jsonl") {
			return strings.TrimSuffix(name, ".jsonl"), parts[1], true
		}
	case "codex":
		if len(parts) == 4 && strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl") {
			id := strings.TrimSuffix(strings.TrimPrefix(name, "rollout-"), ".jsonl")
			if len(id) >= 36 && sessionToken.MatchString(id[len(id)-36:]) {
				id = id[len(id)-36:]
			}
			return id, "", true
		}
	case "agy":
		if len(parts) == 1 && strings.HasSuffix(name, ".db") {
			return strings.TrimSuffix(name, ".db"), "", true
		}
	}
	return "", "", false
}

type sessionScan struct {
	items      []SessionFile
	latestPath string // relative to the configured root
}

// Traverse only known layout levels. Never open session files or follow symlinks.
func scanSessions(root, kind string, now time.Time, recent, limit int) (sessionScan, error) {
	result := sessionScan{items: []SessionFile{}}
	var latestModified time.Time
	maxDepth := map[string]int{"claude": 4, "codex": 4, "agy": 1}[kind]
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		if rel == "." {
			return nil
		}
		depth := len(strings.Split(filepath.ToSlash(rel), "/"))
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if depth >= maxDepth {
				return filepath.SkipDir
			}
			if kind == "claude" && depth == 3 && d.Name() != "subagents" {
				return filepath.SkipDir
			}
			if kind == "codex" {
				if _, e := strconv.Atoi(d.Name()); e != nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		id, parent, ok := validSessionPath(kind, rel)
		if !ok {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		modified := info.ModTime()
		if result.latestPath == "" || modified.After(latestModified) {
			result.latestPath = rel
			latestModified = modified
		}
		if modified.Unix() < now.Unix()-int64(recent) {
			return nil
		}
		result.items = append(result.items, SessionFile{Kind: kind, ID: id, ParentID: parent, ModifiedAt: modified.Unix(), Size: info.Size(), path: rel})
		if len(result.items) > 2*limit {
			sortSessions(result.items)
			result.items = result.items[:limit]
		}
		return nil
	})
	sortSessions(result.items)
	if len(result.items) > limit {
		result.items = result.items[:limit]
	}
	return result, err
}
func sortSessions(s []SessionFile) {
	sort.Slice(s, func(i, j int) bool {
		if (s[i].ParentID == "") != (s[j].ParentID == "") {
			return s[i].ParentID == ""
		}
		if s[i].ModifiedAt == s[j].ModifiedAt {
			return s[i].Kind+s[i].ID < s[j].Kind+s[j].ID
		}
		return s[i].ModifiedAt > s[j].ModifiedAt
	})
}
func agentsLoop(ctx context.Context, c Config, cache *Cache) {
	periodic(ctx, time.Duration(c.MetadataSeconds)*time.Second, func() {
		now := time.Now()
		s := AgentSnapshot{Status: good(now), Processes: []AgentProcess{}, Sessions: []SessionFile{}, SessionSources: []SessionSource{}}
		items, e := scanProcesses(c.ProcRoot, now)
		if e != nil {
			s.Status = bad("process scan unavailable")
		} else {
			s.Processes = items
		}
		for _, source := range []struct{ kind, root string }{{"claude", c.ClaudeRoot}, {"codex", c.CodexRoot}, {"agy", c.AgyRoot}} {
			scan, e := scanSessions(source.root, source.kind, now, c.SessionRecentSeconds, c.SessionLimit)
			status := good(now)
			if e != nil {
				status = bad("session metadata scan unavailable or incomplete")
			}
			s.SessionSources = append(s.SessionSources, SessionSource{source.kind, status})
			s.Sessions = append(s.Sessions, scan.items...)
			if source.kind == "codex" {
				latest := ""
				if e == nil {
					latest = scan.latestPath
				}
				u := sampleUsage(source.root, latest, now)
				applyUsageSnapshot(c.UsageSnapshot, c.UsageStaleSeconds, &u, now)
				cache.put("usage", u)
			}
		}
		sortSessions(s.Sessions)
		if len(s.Sessions) > c.SessionLimit {
			s.Sessions = s.Sessions[:c.SessionLimit]
		}
		addAgentActivity(s.Sessions, c, now)
		cache.put("agents", s)
	})
}
