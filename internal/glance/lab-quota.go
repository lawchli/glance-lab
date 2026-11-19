package glance

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

type labUsageDetail struct {
	Label   string
	Value   string
	Summary string
	Warn    bool
}

var labPaceDuration = regexp.MustCompile(`(\d+)\s*([dhms])\b`)

func labQuotaDetails(node gjson.Result) (details, pace []labUsageDetail) {
	if resets := node.Get("reset_credits"); resets.Get("available").Type == gjson.Number {
		value := fmt.Sprintf("%d 次", resets.Get("available").Int())
		if expires := resets.Get("next_expires_at").Int(); expires > 0 {
			value += " · 最近到期 " + time.Unix(expires, 0).Local().Format("01-02 15:04")
		}
		details = append(details, labUsageDetail{Label: "可用重置", Value: value})
	}
	if extra := node.Get("extra_usage"); extra.Get("used").Type == gjson.Number && extra.Get("limit").Type == gjson.Number {
		unit := extra.Get("unit").String()
		if strings.EqualFold(unit, "credits") {
			unit = "额度"
		}
		value := strings.TrimSpace(fmt.Sprintf("%g / %g %s", extra.Get("used").Float(), extra.Get("limit").Float(), unit))
		details = append(details, labUsageDetail{Label: "特殊额度已用", Value: value})
	}
	if credits := node.Get("credits"); credits.Get("available").Bool() && credits.Get("remaining").Type == gjson.Number {
		details = append(details, labUsageDetail{Label: "额外余额", Value: fmt.Sprintf("%g", credits.Get("remaining").Float())})
	}

	for _, window := range []struct{ key, label string }{{"primary", "5 小时"}, {"secondary", "每周"}} {
		raw := strings.TrimSpace(node.Get("pace." + window.key).String())
		if raw == "" {
			continue
		}
		item := labUsageDetail{Label: window.label}
		var parts []string
		for _, part := range strings.Split(raw, "|") {
			part = strings.TrimSpace(part)
			switch {
			case part == "Lasts until reset":
				item.Summary = "可用至重置"
				part = item.Summary
			case strings.HasPrefix(part, "Runs out in "), strings.HasPrefix(part, "Projected empty in "):
				item.Summary, item.Warn = "预计提前耗尽", true
				_, remaining, _ := strings.Cut(part, " in ")
				remaining = labPaceDuration.ReplaceAllStringFunc(remaining, func(token string) string {
					units := map[byte]string{'d': "天", 'h': "小时", 'm': "分", 's': "秒"}
					return strings.TrimSpace(token[:len(token)-1]) + units[token[len(token)-1]]
				})
				part = "预计 " + strings.ReplaceAll(remaining, " ", "") + "后耗尽"
			case strings.HasSuffix(part, " in deficit"):
				part = "超出计划 " + strings.TrimSuffix(part, " in deficit")
				if item.Summary == "" {
					item.Summary, item.Warn = "超出计划", true
				}
			case strings.HasSuffix(part, " in reserve"):
				part = "低于计划 " + strings.TrimSuffix(part, " in reserve")
				if item.Summary == "" {
					item.Summary = "低于计划"
				}
			case strings.HasPrefix(part, "Expected ") && strings.HasSuffix(part, " used"):
				part = "计划用量 " + strings.TrimSuffix(strings.TrimPrefix(part, "Expected "), " used")
			}
			if part != "" {
				parts = append(parts, part)
			}
		}
		item.Value = strings.Join(parts, " · ")
		if item.Summary == "" {
			item.Summary = "用量预测"
		}
		pace = append(pace, item)
	}
	return details, pace
}
