package glance

import (
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

type labAgentEvent struct {
	Time     string
	DateTime string
	Label    string
	Preview  string
}

func (s labAgentSession) HasEvents() bool {
	return len(s.Events) > 0 || len(s.Children) > 0
}

func parseLabAgentSession(node gjson.Result, now int64) labAgentSession {
	id := node.Get("id").String()
	kind := node.Get("kind").String()
	modified := node.Get("modified_at").Int()
	session := labAgentSession{
		ID:           id,
		ShortID:      id[:min(len(id), 8)],
		Kind:         kind,
		KindLabel:    formatAgentKind(kind),
		ModifiedAt:   modified,
		RelativeText: formatRelativeTimeCN(modified),
		SizeText:     formatBytesShort(node.Get("size").Float()),
		IsRecent:     modified > 0 && now-modified < 180,
	}
	events := node.Get("recent_events").Array()
	for i := len(events) - 1; i >= max(0, len(events)-5); i-- {
		event := events[i]
		seconds := event.Get("time").Int()
		if seconds <= 0 {
			continue
		}
		stamp := time.Unix(seconds, 0).Local()
		label := "会话事件"
		if tool := event.Get("tool").String(); tool != "" {
			label = tool
		} else {
			switch event.Get("role").String() {
			case "assistant":
				label = "助手"
			case "user":
				label = "用户"
			case "system":
				label = "系统"
			default:
				switch event.Get("type").String() {
				case "tool_call":
					label = "工具调用"
				case "tool_result":
					label = "工具结果"
				case "item_started":
					label = "事件开始"
				case "item_completed":
					label = "事件完成"
				case "turn_started", "task_started":
					label = "回合开始"
				case "turn_completed", "task_complete":
					label = "回合完成"
				case "queue-operation":
					label = "队列操作"
				case "reasoning":
					label = "推理"
				}
			}
		}
		preview := strings.Join(strings.Fields(event.Get("preview").String()), " ")
		if preview == "Tool call" {
			preview = "工具调用"
		} else if preview == "Tool result" {
			preview = "工具结果"
		} else if preview == "Command execution" {
			preview = "命令执行"
		}
		session.Events = append(session.Events, labAgentEvent{
			Time: stamp.Format("15:04:05"), DateTime: stamp.Format(time.RFC3339),
			Label: label, Preview: preview,
		})
	}
	return session
}
