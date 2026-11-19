package glance

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	labRefreshCookieName  = "lab_refresh"
	labCurveCacheInterval = 6 * time.Second
	labPartAttrPrefix     = `data-lab-part="`
)

type labRefreshOption struct {
	Key   string
	Label string
	Ms    int
}

var labRefreshOptions = []labRefreshOption{
	{Key: "1s", Label: "1 秒", Ms: 1000},
	{Key: "2s", Label: "2 秒", Ms: 2000},
	{Key: "5s", Label: "5 秒", Ms: 5000},
	{Key: "10s", Label: "10 秒", Ms: 10000},
	{Key: "30s", Label: "30 秒", Ms: 30000},
	{Key: "off", Label: "暂停", Ms: 0},
}

func normalizeLabRefreshInterval(raw string) (string, int) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "1s", "1", "1000", "1000ms":
		return "1s", 1000
	case "2s", "2", "2000", "2000ms":
		return "2s", 2000
	case "5s", "5", "5000", "5000ms":
		return "5s", 5000
	case "10s", "10", "10000", "10000ms":
		return "10s", 10000
	case "30s", "30", "30000", "30000ms":
		return "30s", 30000
	case "off", "pause", "paused", "0", "0s", "0ms", "none", "false", "暂停":
		return "off", 0
	default:
		return "1s", 1000
	}
}

func resolveLabRefreshForRequest(r *http.Request) (string, int) {
	if r == nil {
		return "1s", 1000
	}
	if q := strings.TrimSpace(r.URL.Query().Get("refresh")); q != "" {
		return normalizeLabRefreshInterval(q)
	}
	if c, err := r.Cookie(labRefreshCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return normalizeLabRefreshInterval(c.Value)
	}
	return "1s", 1000
}

type labHTMLPart struct {
	Key  string
	Hash string
	HTML string
}

func hashStringFNV36(s string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return strconv.FormatUint(uint64(h.Sum32()), 36)
}

func isTagNameBoundary(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '>' || b == '/'
}

func findMatchingCloseTag(htmlStr string, start int, tagName string) int {
	openToken := "<" + tagName
	closeToken := "</" + tagName + ">"
	depth := 1
	pos := start
	for pos < len(htmlStr) {
		nextClose := strings.Index(htmlStr[pos:], closeToken)
		if nextClose < 0 {
			return -1
		}
		absClose := pos + nextClose

		// Count any nested <tagName before absClose
		sub := htmlStr[pos:absClose]
		searchPos := 0
		for {
			relOpen := strings.Index(sub[searchPos:], openToken)
			if relOpen < 0 {
				break
			}
			afterTag := searchPos + relOpen + len(openToken)
			if afterTag < len(sub) && isTagNameBoundary(sub[afterTag]) {
				depth++
			}
			searchPos = afterTag
		}

		depth--
		if depth == 0 {
			return absClose
		}
		pos = absClose + len(closeToken)
	}
	return -1
}

// extractLabWidgetParts splits a rendered widget HTML string into a structural shell hash
// and a list of hashed data-lab-part="KEY" innerHTML sub-fragments.
// Any change outside a part element alters shellHash (triggering a full widget morph),
// while changes inside a part element only alter that part's hash.
func extractLabWidgetParts(htmlStr string) (shellHash string, parts []labHTMLPart) {
	if !strings.Contains(htmlStr, labPartAttrPrefix) {
		return hashStringFNV36(htmlStr), nil
	}

	shellHasher := fnv.New32a()
	seenKeys := make(map[string]bool, 16)
	cursor := 0

	for cursor < len(htmlStr) {
		relAttr := strings.Index(htmlStr[cursor:], labPartAttrPrefix)
		if relAttr < 0 {
			_, _ = shellHasher.Write([]byte(htmlStr[cursor:]))
			break
		}
		attrPos := cursor + relAttr
		keyStart := attrPos + len(labPartAttrPrefix)
		relKeyEnd := strings.IndexByte(htmlStr[keyStart:], '"')
		if relKeyEnd <= 0 {
			return hashStringFNV36(htmlStr), nil
		}
		key := htmlStr[keyStart : keyStart+relKeyEnd]
		if seenKeys[key] || strings.ContainsAny(key, " \t\r\n,=") {
			return hashStringFNV36(htmlStr), nil
		}
		seenKeys[key] = true

		// Walk backwards from attrPos to find '<tagName'
		ltPos := strings.LastIndexByte(htmlStr[cursor:attrPos], '<')
		if ltPos < 0 {
			return hashStringFNV36(htmlStr), nil
		}
		absLt := cursor + ltPos
		tagStart := absLt + 1
		tagEnd := tagStart
		for tagEnd < attrPos && !isTagNameBoundary(htmlStr[tagEnd]) {
			tagEnd++
		}
		tagName := htmlStr[tagStart:tagEnd]
		if tagName == "" {
			return hashStringFNV36(htmlStr), nil
		}

		// Find end of opening tag '>'
		afterAttr := keyStart + relKeyEnd + 1
		relGt := strings.IndexByte(htmlStr[afterAttr:], '>')
		if relGt < 0 {
			return hashStringFNV36(htmlStr), nil
		}
		contentStart := afterAttr + relGt + 1

		contentEnd := findMatchingCloseTag(htmlStr, contentStart, tagName)
		if contentEnd < 0 {
			return hashStringFNV36(htmlStr), nil
		}

		// Write everything up to contentStart (including the opening tag) to shellHasher
		_, _ = shellHasher.Write([]byte(htmlStr[cursor:contentStart]))

		partContent := htmlStr[contentStart:contentEnd]
		parts = append(parts, labHTMLPart{
			Key:  key,
			Hash: hashStringFNV36(partContent),
			HTML: partContent,
		})

		cursor = contentEnd
	}

	if len(parts) == 0 {
		return hashStringFNV36(htmlStr), nil
	}
	return strconv.FormatUint(uint64(shellHasher.Sum32()), 36), parts
}

func parseLabPageState(raw string) map[string]string {
	out := make(map[string]string, 32)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	for _, token := range strings.Split(raw, ",") {
		token = strings.TrimSpace(token)
		if eq := strings.IndexByte(token, '='); eq > 0 && eq < len(token)-1 {
			out[token[:eq]] = token[eq+1:]
		}
	}
	return out
}

type labWidgetDelta struct {
	ID    uint64            `json:"id"`
	Key   string            `json:"key,omitempty"`
	HTML  string            `json:"html,omitempty"`
	Parts map[string]string `json:"parts,omitempty"`
}

type labPageDeltaResponse struct {
	State     string           `json:"state"`
	UpdatedAt int64            `json:"updated_at"`
	Widgets   []labWidgetDelta `json:"widgets"`
}

func widgetLabKeyOf(w widget) string {
	if kw, ok := w.(interface{ getLabKey() string }); ok {
		return kw.getLabKey()
	}
	return ""
}

func collectPageWidgets(p *page) []widget {
	list := make([]widget, 0, len(p.HeadWidgets)+12)
	list = append(list, p.HeadWidgets...)
	for c := range p.Columns {
		list = append(list, p.Columns[c].Widgets...)
	}
	return list
}

func appendWidgetStateEntry(stateBuf *strings.Builder, wid uint64, htmlStr string) (string, []labHTMLPart) {
	widStr := strconv.FormatUint(wid, 10)
	shellHash, parts := extractLabWidgetParts(htmlStr)
	appendKV := func(k, v string) {
		if stateBuf.Len() > 0 {
			stateBuf.WriteByte(',')
		}
		stateBuf.WriteString(k)
		stateBuf.WriteByte('=')
		stateBuf.WriteString(v)
	}
	appendKV(widStr, shellHash)
	for _, pt := range parts {
		appendKV(widStr+"."+pt.Key, pt.Hash)
	}
	return shellHash, parts
}

func buildLabPageDelta(p *page, prefs *labViewPrefs, clientState map[string]string) labPageDeltaResponse {
	td := templateData{
		Page: p,
		Request: templateRequestData{
			LabPrefs: prefs,
		},
	}

	allWidgets := collectPageWidgets(p)
	var stateBuf strings.Builder
	deltas := make([]labWidgetDelta, 0, 4)

	for _, w := range allWidgets {
		wid := w.GetID()
		widStr := strconv.FormatUint(wid, 10)
		wKey := widgetLabKeyOf(w)
		htmlStr := string(td.RenderWidget(w))

		shellHash, parts := appendWidgetStateEntry(&stateBuf, wid, htmlStr)

		clientShell, hasClientShell := clientState[widStr]
		if !hasClientShell || clientShell != shellHash {
			deltas = append(deltas, labWidgetDelta{
				ID:   wid,
				Key:  wKey,
				HTML: htmlStr,
			})
			continue
		}

		if len(parts) > 0 {
			var changedParts map[string]string
			for _, pt := range parts {
				if clientState[widStr+"."+pt.Key] != pt.Hash {
					if changedParts == nil {
						changedParts = make(map[string]string, 4)
					}
					changedParts[pt.Key] = pt.HTML
				}
			}
			if len(changedParts) > 0 {
				deltas = append(deltas, labWidgetDelta{
					ID:    wid,
					Key:   wKey,
					Parts: changedParts,
				})
			}
		}
	}

	return labPageDeltaResponse{
		State:     stateBuf.String(),
		UpdatedAt: time.Now().Unix(),
		Widgets:   deltas,
	}
}

func writeHTTPBytesWithOptionalGzip(w http.ResponseWriter, r *http.Request, contentType string, raw []byte) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Cache-Control", "no-store")

	if len(raw) >= 512 && r != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		var gzBuf bytes.Buffer
		gz := gzip.NewWriter(&gzBuf)
		if _, err := gz.Write(raw); err == nil && gz.Close() == nil {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Vary", "Accept-Encoding")
			_, _ = w.Write(gzBuf.Bytes())
			return
		}
	}
	_, _ = w.Write(raw)
}

func (a *application) handleLabPageDeltaRequest(w http.ResponseWriter, r *http.Request) {
	if a.handleUnauthorizedResponse(w, r, showUnauthorizedJSON) {
		return
	}

	page, exists := a.slugToPage[r.PathValue("page")]
	if !exists {
		a.handleNotFound(w, r)
		return
	}

	prefs := parseLabViewPrefs(r)
	rawState := r.Header.Get("X-Lab-State")
	if rawState == "" {
		rawState = r.URL.Query().Get("_state")
	}
	clientState := parseLabPageState(rawState)

	var delta labPageDeltaResponse
	func() {
		page.mu.Lock()
		defer page.mu.Unlock()

		page.updateOutdatedWidgets()
		delta = buildLabPageDelta(page, prefs, clientState)
	}()

	payload, err := json.Marshal(delta)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(err.Error()))
		return
	}

	writeHTTPBytesWithOptionalGzip(w, r, "application/json; charset=utf-8", payload)
}
