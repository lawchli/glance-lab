package main

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	activityTailBytes = 128 << 10
	activityWindow    = 10 * time.Minute
	maxRecentEvents   = 5
	maxPreviewRunes   = 160
)

type AgentEvent struct {
	Time    int64  `json:"time"`
	Type    string `json:"type"`
	Role    string `json:"role,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Preview string `json:"preview"`
}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)-----BEGIN [^-\r\n]*PRIVATE KEY-----.*?(?:-----END [^-\r\n]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`(?i)(?:sk-|gh[pousr]_|github_pat_|hf_|xox[baprs]-|AIza|AKIA|ASIA)[a-z0-9_./+=-]+`),
	regexp.MustCompile(`(?i)\b(?:bearer\s+|(?:api[-_ ]?key|access[-_ ]?token|secret|password)\s*["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,;]+)`),
	regexp.MustCompile(`(?i)[a-f0-9]{24,}|eyJ[a-z0-9_=-]+\.[a-z0-9_=-]+(?:\.[a-z0-9_=-]+)?`),
}
var opaqueToken = regexp.MustCompile(`(?i)[a-z0-9_+/=-]{40,}`)

func eventPreview(s string) string {
	s = stripANSI(s)
	for _, pattern := range secretPatterns {
		s = pattern.ReplaceAllString(s, "…")
	}
	s = opaqueToken.ReplaceAllString(s, "…")
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxPreviewRunes {
		return s
	}
	i := 0
	for offset := range s {
		if i == maxPreviewRunes-1 {
			return s[:offset] + "…"
		}
		i++
	}
	return s
}

var eventIdentifier = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.:-]{0,159}$`)

func eventLabel(s string) string {
	if !eventIdentifier.MatchString(s) {
		return ""
	}
	// Long names such as MCP tool identifiers are allowed, but known key patterns
	// must never appear in metadata either.
	for _, pattern := range secretPatterns {
		if pattern.MatchString(s) {
			return "…"
		}
	}
	if opaqueToken.MatchString(s) && !strings.HasPrefix(s, "mcp__") {
		return "…"
	}
	return s
}

type eventContent struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	Text      string `json:"text"`
	ID        string `json:"id"`
	ToolUseID string `json:"tool_use_id"`
}

type transcriptRecord struct {
	Type      string            `json:"type"`
	Role      string            `json:"role"`
	Name      string            `json:"name"`
	CallID    string            `json:"call_id"`
	Timestamp time.Time         `json:"timestamp"`
	Message   json.RawMessage   `json:"message"`
	Payload   json.RawMessage   `json:"payload"`
	Content   json.RawMessage   `json:"content"`
	Item      *transcriptRecord `json:"item"`
}

func messagePreview(content json.RawMessage) string {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return plain
	}
	var blocks []eventContent
	if json.Unmarshal(content, &blocks) == nil {
		for _, b := range blocks {
			switch b.Type {
			case "text", "Text", "input_text", "output_text":
				if b.Text != "" {
					return b.Text
				}
			}
		}
	}
	return ""
}

func previewClaude(r transcriptRecord, e *AgentEvent, tools map[string]string) {
	var msg transcriptRecord
	if json.Unmarshal(r.Message, &msg) != nil {
		return
	}
	e.Role = eventLabel(msg.Role)
	var blocks []eventContent
	if json.Unmarshal(msg.Content, &blocks) == nil {
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				name := eventLabel(b.Name)
				if b.ID != "" {
					tools[b.ID] = name
				}
				if e.Tool == "" {
					e.Tool = name
				}
				e.Type, e.Preview = "tool_call", "Tool call"
			case "tool_result":
				e.Type, e.Tool, e.Preview = "tool_result", tools[b.ToolUseID], "Tool result"
				return
			}
		}
	}
	if e.Type != "tool_call" && (e.Role == "assistant" || e.Role == "user") {
		e.Preview = messagePreview(msg.Content)
	}
}

func previewCodex(r transcriptRecord, e *AgentEvent, tools map[string]string) {
	var p transcriptRecord
	if json.Unmarshal(r.Payload, &p) != nil {
		return
	}
	if label := eventLabel(p.Type); label != "" {
		e.Type = label
	}
	switch p.Type {
	case "message":
		e.Role = eventLabel(p.Role)
		if p.Role == "assistant" || p.Role == "user" {
			e.Preview = messagePreview(p.Content)
		}
	case "user_message", "agent_message":
		e.Role = "assistant"
		if p.Type == "user_message" {
			e.Role = "user"
		}
		e.Preview = messagePreview(p.Message)
	case "function_call", "custom_tool_call", "mcp_tool_call":
		e.Tool, e.Preview = eventLabel(p.Name), "Tool call"
		if p.CallID != "" {
			tools[p.CallID] = e.Tool
		}
	case "function_call_output", "custom_tool_call_output", "mcp_tool_call_output":
		e.Tool, e.Preview = tools[p.CallID], "Tool result"
	case "exec_command_begin", "exec_command_end":
		e.Tool, e.Preview = "exec", "Command execution"
	case "item_started", "item_completed":
		if p.Item == nil {
			return
		}
		switch p.Item.Type {
		case "CommandExecution", "command_execution":
			e.Tool, e.Preview = "exec", "Command execution"
		case "AgentMessage", "agent_message":
			e.Role, e.Preview = "assistant", messagePreview(p.Item.Content)
		}
	}
}

func parseAgentEvents(kind string, tail []byte) []AgentEvent {
	var recent [maxRecentEvents]AgentEvent
	count := 0
	tools := map[string]string{}
	for len(tail) != 0 {
		var line []byte
		line, tail, _ = bytes.Cut(tail, []byte{'\n'})
		var record transcriptRecord
		if json.Unmarshal(line, &record) != nil || record.Timestamp.IsZero() {
			continue
		}
		event := AgentEvent{Time: record.Timestamp.Unix(), Type: eventLabel(record.Type)}
		if event.Type == "" {
			continue
		}
		switch kind {
		case "claude":
			previewClaude(record, &event, tools)
		case "codex":
			previewCodex(record, &event, tools)
		}
		event.Preview = eventPreview(event.Preview)
		recent[count%len(recent)] = event
		count++
	}
	events := make([]AgentEvent, 0, min(count, len(recent)))
	for i := max(0, count-len(recent)); i < count; i++ {
		events = append(events, recent[i%len(recent)])
	}
	return events
}

func addAgentActivity(sessions []SessionFile, c Config, now time.Time) {
	roots := map[string]*os.Root{}
	defer func() {
		for _, root := range roots {
			if root != nil {
				root.Close()
			}
		}
	}()
	for i := range sessions {
		session := &sessions[i]
		if session.Kind == "agy" || session.ModifiedAt < now.Add(-activityWindow).Unix() {
			continue
		}
		root, opened := roots[session.Kind]
		if !opened {
			path := c.CodexRoot
			if session.Kind == "claude" {
				path = c.ClaudeRoot
			}
			root, _ = os.OpenRoot(path)
			roots[session.Kind] = root
		}
		if root != nil {
			data, _, err := boundedTail(root, session.path, activityTailBytes, "\n")
			if err == nil {
				session.RecentEvents = parseAgentEvents(session.Kind, data)
			}
		}
	}
}
