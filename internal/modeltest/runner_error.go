package modeltest

import (
	"encoding/json"
	"fmt"
	"strings"
)

func upstreamErrorSummary(body []byte) (string, string) {
	var payload struct {
		Error any `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", summarizeNonJSONErrorBody(body)
	}

	switch value := payload.Error.(type) {
	case map[string]any:
		code := stringify(value["code"])
		message := stringify(value["message"])
		if message == "" {
			message = stringify(value["type"])
		}
		return code, message
	case string:
		return "", value
	default:
		return "", ""
	}
}

func summarizeNonJSONErrorBody(body []byte) string {
	text := strings.TrimSpace(string(body))
	if text == "" {
		return ""
	}
	lower := strings.ToLower(text)
	if strings.Contains(lower, "<html") || strings.Contains(lower, "<body") || strings.Contains(lower, "<h1") {
		title := firstBetween(text, "<title>", "</title>")
		if title == "" {
			title = firstBetween(text, "<h1>", "</h1>")
		}
		server := lastBetween(text, "<center>", "</center>")
		if title != "" {
			if server != "" && !strings.EqualFold(server, title) {
				return fmt.Sprintf("upstream returned HTML error page: %s (%s)", cleanHTMLText(title), cleanHTMLText(server))
			}
			return fmt.Sprintf("upstream returned HTML error page: %s", cleanHTMLText(title))
		}
		return "upstream returned HTML error page"
	}
	return trimErrorText(text)
}

func firstBetween(value, start, end string) string {
	lower := strings.ToLower(value)
	startIdx := strings.Index(lower, strings.ToLower(start))
	if startIdx < 0 {
		return ""
	}
	startIdx += len(start)
	endIdx := strings.Index(lower[startIdx:], strings.ToLower(end))
	if endIdx < 0 {
		return ""
	}
	return strings.TrimSpace(value[startIdx : startIdx+endIdx])
}

func lastBetween(value, start, end string) string {
	lower := strings.ToLower(value)
	startLower := strings.ToLower(start)
	endLower := strings.ToLower(end)
	searchFrom := 0
	last := ""
	for {
		startIdx := strings.Index(lower[searchFrom:], startLower)
		if startIdx < 0 {
			return last
		}
		startIdx += searchFrom + len(start)
		endIdx := strings.Index(lower[startIdx:], endLower)
		if endIdx < 0 {
			return last
		}
		last = strings.TrimSpace(value[startIdx : startIdx+endIdx])
		searchFrom = startIdx + endIdx + len(end)
	}
}

func cleanHTMLText(value string) string {
	value = stripHTMLTags(value)
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	return strings.Join(strings.Fields(value), " ")
}

func stripHTMLTags(value string) string {
	var out strings.Builder
	inTag := false
	for _, r := range value {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
		default:
			if !inTag {
				out.WriteRune(r)
			}
		}
	}
	return out.String()
}

func stringify(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%.0f", v)
	case json.Number:
		return v.String()
	default:
		return ""
	}
}
