package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const (
	maxTailLines = 150
	logTailBytes = 64 << 10
	regularRead  = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
)

type Progress struct {
	Percent float64 `json:"percent"`
	Raw     string  `json:"raw"`
}

var progressPatterns = []struct {
	pattern *regexp.Regexp
	ratio   bool
}{
	{regexp.MustCompile(`(?:^|[^\w.+-])(\d+(?:\.\d+)?)%\s*\|`), false},
	{regexp.MustCompile(`(?i)\b(?:step|epoch)\s*[:=]?\s*(\d+)\s*/\s*(\d+)\b`), true},
	{regexp.MustCompile(`\[\s*(\d+)\s*/\s*(\d+)\s*\]`), true},
	{regexp.MustCompile(`(?:^|[^\w.+-])(\d+(?:\.\d+)?)%(?:$|[^\w])`), false},
}

func detectProgress(lines []string) *Progress {
	for i := len(lines) - 1; i >= max(0, len(lines)-20); i-- {
		for _, pattern := range progressPatterns {
			m := pattern.pattern.FindStringSubmatch(lines[i])
			if m == nil {
				continue
			}
			p, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				continue
			}
			if pattern.ratio {
				total, err := strconv.ParseFloat(m[2], 64)
				if err != nil || total <= 0 {
					continue
				}
				p = 100 * (p / total)
			}
			if p >= 0 && p <= 100 {
				return &Progress{Percent: p, Raw: lines[i]}
			}
		}
	}
	return nil
}

// Strip CSI, OSC and other terminal escape strings before handling carriage returns.
var ansiEscape = regexp.MustCompile("(?:\\x1b\\[|\u009b)[0-?]*[ -/]*[@-~]|(?:\\x1b\\]|\u009d)[^\\x07\\x1b\u009c]*(?:\\x07|\\x1b\\\\|\u009c|$)|\\x1b[PX^_][^\\x1b\u009c]*(?:\\x1b\\\\|\u009c|$)|\\x1b[ -/]*[0-~]")

func stripANSI(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return -1
		}
		return r
	}, ansiEscape.ReplaceAllString(s, ""))
}

func lastLines(lines []string, n int) []string {
	return lines[max(0, len(lines)-n):]
}

func outputLines(data []byte) []string {
	s := stripANSI(string(data))
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if s == "" {
		return []string{}
	}
	return lastLines(strings.Split(strings.TrimSuffix(s, "\n"), "\n"), maxTailLines)
}

type regularOpener interface {
	OpenFile(string, int, os.FileMode) (*os.File, error)
	Lstat(string) (os.FileInfo, error)
}

type localFiles struct{}

func (localFiles) OpenFile(path string, flag int, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag, mode)
}

func (localFiles) Lstat(path string) (os.FileInfo, error) {
	return os.Lstat(path)
}

func openRegular(root regularOpener, path string) (*os.File, os.FileInfo, error) {
	before, err := root.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, nil, errors.New("regular file unavailable")
	}
	f, err := root.OpenFile(path, regularRead, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		f.Close()
		return nil, nil, errors.New("regular file unavailable")
	}
	return f, info, nil
}

// Start at a line boundary when the byte limit cuts through the file.
func boundedTail(root regularOpener, path string, limit int64, separators string) ([]byte, os.FileInfo, error) {
	f, info, err := openRegular(root, path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	size := min(info.Size(), limit)
	offset := info.Size() - size
	data := make([]byte, size)
	if _, err := f.ReadAt(data, offset); err != nil && size != 0 {
		return nil, nil, err
	}
	if offset > 0 {
		i := bytes.IndexAny(data, separators)
		if i == -1 {
			data = data[:0]
		} else {
			if data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n' {
				i++
			}
			data = data[i+1:]
		}
	}
	return data, info, nil
}

type TextTail struct {
	Tail     []string  `json:"tail"`
	Progress *Progress `json:"progress,omitempty"`
}

func makeTextTail(data []byte) TextTail {
	lines := outputLines(data)
	return TextTail{Tail: lines, Progress: detectProgress(lines)}
}

type TmuxPane struct {
	TextTail
	CapturedAt int64 `json:"captured_at"`
	LineCount  int   `json:"line_count"`
	Stale      bool  `json:"stale"`
}

type paneIndexEntry struct {
	session, file string
	capturedAt    int64
	lineCount     int
}

func parsePaneIndex(r io.Reader) ([]paneIndexEntry, error) {
	reader := csv.NewReader(r)
	reader.Comma = '\t'
	reader.FieldsPerRecord = 4
	var entries []paneIndexEntry
	for {
		fields, err := reader.Read()
		if err == io.EOF {
			return entries, nil
		}
		if err != nil {
			return entries, err
		}
		if (fields[0] == "session_name" || fields[0] == "session") && fields[1] == "filename" {
			continue
		}
		capturedAt, timeErr := strconv.ParseInt(fields[2], 10, 64)
		lineCount, linesErr := strconv.Atoi(fields[3])
		file := fields[1]
		if fields[0] == "" || file == "" || file == "." || file == ".." || file != filepath.Base(file) || timeErr != nil || linesErr != nil || capturedAt <= 0 || lineCount < 0 {
			continue
		}
		if !strings.HasSuffix(file, ".txt") {
			file += ".txt"
		}
		entries = append(entries, paneIndexEntry{fields[0], file, capturedAt, lineCount})
	}
}

func readTmuxPanes(dir string, now time.Time, staleSeconds int) map[string]TmuxPane {
	panes := map[string]TmuxPane{}
	if dir == "" {
		return panes
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return panes
	}
	defer root.Close()
	index, info, err := openRegular(root, "index.tsv")
	if err != nil {
		return panes
	}
	defer index.Close()
	if info.Size() > 1<<20 {
		return panes
	}
	entries, _ := parsePaneIndex(io.LimitReader(index, 1<<20))
	for _, entry := range entries {
		data, _, err := boundedTail(root, entry.file, logTailBytes, "\n\r")
		if err == nil {
			panes[entry.session] = TmuxPane{
				TextTail:   makeTextTail(data),
				CapturedAt: entry.capturedAt,
				LineCount:  entry.lineCount,
				Stale:      now.Unix()-entry.capturedAt > int64(staleSeconds),
			}
		}
	}
	return panes
}

type LogConfig struct {
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
	Glob string `json:"glob,omitempty"`
	Kind string `json:"kind"`
}

type LogFile struct {
	Status
	TextTail
	Name       string `json:"name"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Size       int64  `json:"size"`
	ModifiedAt int64  `json:"modified_at"`
}

type LogsSnapshot struct {
	Status
	Logs []LogFile `json:"logs"`
}

func latestLog(pattern string) string {
	paths, err := filepath.Glob(pattern)
	if err != nil {
		return ""
	}
	var latest string
	var modified time.Time
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err == nil && info.Mode().IsRegular() && (latest == "" || info.ModTime().After(modified)) {
			latest, modified = path, info.ModTime()
		}
	}
	return latest
}

func readLog(c LogConfig, now time.Time) LogFile {
	path := c.Path
	if c.Glob != "" {
		path = latestLog(c.Glob)
	}
	out := LogFile{Status: bad("log file unavailable"), Name: c.Name, Kind: c.Kind, Path: path, TextTail: TextTail{Tail: []string{}}}
	if path == "" {
		return out
	}
	data, info, err := boundedTail(localFiles{}, path, logTailBytes, "\n\r")
	if err == nil {
		out.Status = good(now)
		out.Size = info.Size()
		out.ModifiedAt = info.ModTime().Unix()
		out.TextTail = makeTextTail(data)
	}
	return out
}

func logsLoop(ctx context.Context, c Config, cache *Cache) {
	periodic(ctx, time.Duration(c.SampleSeconds)*time.Second, func() {
		sampleLogs(c, cache)
	})
}

func sampleLogs(c Config, cache *Cache) {
	now := time.Now()
	s := LogsSnapshot{Status: good(now), Logs: make([]LogFile, 0, len(c.Logs))}
	files := make(map[string]LogFile, len(c.Logs))
	for _, config := range c.Logs {
		file := readLog(config, now)
		files[file.Name] = file
		file.Tail = lastLines(file.Tail, c.TailLines)
		s.Logs = append(s.Logs, file)
	}
	cache.publishLogs(s, files)
}
