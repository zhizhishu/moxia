package relay

import (
	"encoding/json"
	"mime"
	"net/http"
	"strings"
)

// scopedProtocolHeader 是允许保留值的安全协议元数据精确白名单；其它头只保存名字与隐藏标记。
func scopedProtocolHeader(name string) bool {
	return scopedProtocolHeaderShape(name) != nil
}

// scopedProtocolHeaderShape returns the exact value-shape check for a safe header.
// Every accepted value is bounded by length and restricted to the header's real
// charset/grammar so arbitrary user text cannot slip into the scoped debug log.
func scopedProtocolHeaderShape(name string) func(string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "accept":
		return scopedAcceptHeader
	case "accept-encoding":
		return scopedAcceptEncodingHeader
	case "accept-language":
		return scopedAcceptLanguageHeader
	case "cache-control":
		return scopedCacheControlHeader
	case "connection", "content-encoding", "transfer-encoding":
		return scopedSimpleTokenListHeader
	case "server":
		return scopedServerHeader
	case "user-agent":
		return scopedUserAgentHeader
	case "anthropic-beta", "openai-beta", "x-codex-beta-features",
		"x-codex-exclude", "x-codex-exclude-stream-fields":
		return scopedFlagListHeader
	case "content-length", "openai-processing-ms", "x-stainless-timeout",
		"x-stainless-read-timeout", "x-stainless-connect-timeout", "x-stainless-retry-count":
		return scopedDigitsHeader
	case "originator", "x-request-id", "request-id", "x-stainless-lang",
		"x-stainless-runtime", "x-stainless-runtime-version", "x-stainless-package-version",
		"x-stainless-os", "x-stainless-arch", "x-stainless-helper-method",
		"x-codex-window-id", "x-codex-installation-id":
		return scopedTokenHeader
	case "content-type":
		return scopedMediaTypeHeader
	case "date":
		return scopedHTTPDateHeader
	case "retry-after":
		return scopedRetryAfterHeader
	case "anthropic-version":
		return scopedVersionDateHeader
	case "x-codex-turn-metadata":
		return scopedTurnMetadataHeader
	case "x-openai-internal-codex-responses-lite":
		return scopedBoolHeader
	default:
		return nil
	}
}

func scopedHeaderTokenChar(c byte) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func scopedASCIIPrintable(v string, maxLen int) bool {
	if len(v) == 0 || len(v) > maxLen {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

func scopedPrintableHeader(v string) bool {
	return scopedASCIIPrintable(v, 256) && strings.TrimSpace(v) != ""
}

func scopedSimpleTokenListHeader(v string) bool {
	if !scopedASCIIPrintable(v, 128) {
		return false
	}
	items := strings.Split(v, ",")
	if len(items) == 0 || len(items) > 16 {
		return false
	}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || len(item) > 64 {
			return false
		}
		for i := 0; i < len(item); i++ {
			if !scopedHeaderTokenChar(item[i]) {
				return false
			}
		}
	}
	return true
}

func scopedQValue(v string) bool {
	if !strings.HasPrefix(v, "q=") || len(v) < 4 || len(v) > 6 {
		return false
	}
	num := v[2:]
	dot := false
	digits := 0
	for i := 0; i < len(num); i++ {
		c := num[i]
		if c == '.' && !dot {
			dot = true
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
		digits++
	}
	return digits > 0
}

func scopedEncodingToken(item string) bool {
	if item == "*" {
		return true
	}
	if item == "" || len(item) > 32 {
		return false
	}
	for i := 0; i < len(item); i++ {
		if !scopedHeaderTokenChar(item[i]) {
			return false
		}
	}
	return true
}

func scopedEncodingItem(item string) bool {
	parts := strings.Split(item, ";")
	if len(parts) > 2 {
		return false
	}
	if !scopedEncodingToken(strings.TrimSpace(parts[0])) {
		return false
	}
	return len(parts) == 1 || scopedQValue(strings.TrimSpace(parts[1]))
}

func scopedAcceptEncodingHeader(v string) bool {
	if !scopedASCIIPrintable(v, 128) {
		return false
	}
	items := strings.Split(v, ",")
	if len(items) == 0 || len(items) > 16 {
		return false
	}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || !scopedEncodingItem(item) {
			return false
		}
	}
	return true
}

func scopedLanguageTag(tag string) bool {
	if tag == "*" {
		return true
	}
	if tag == "" || len(tag) > 32 {
		return false
	}
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return true
}

func scopedAcceptLanguageHeader(v string) bool {
	if !scopedASCIIPrintable(v, 128) {
		return false
	}
	items := strings.Split(v, ",")
	if len(items) == 0 || len(items) > 16 {
		return false
	}
	for _, item := range items {
		parts := strings.Split(strings.TrimSpace(item), ";")
		if len(parts) > 2 || !scopedLanguageTag(strings.TrimSpace(parts[0])) {
			return false
		}
		if len(parts) == 2 && !scopedQValue(strings.TrimSpace(parts[1])) {
			return false
		}
	}
	return true
}

func scopedMediaRange(item string) bool {
	parts := strings.Split(item, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || len(item) > 96 {
		return false
	}
	for _, part := range parts {
		if part == "*" {
			continue
		}
		for i := 0; i < len(part); i++ {
			if !scopedHeaderTokenChar(part[i]) {
				return false
			}
		}
	}
	return true
}

func scopedAcceptHeader(v string) bool {
	if !scopedASCIIPrintable(v, 256) {
		return false
	}
	items := strings.Split(v, ",")
	if len(items) == 0 || len(items) > 16 {
		return false
	}
	for _, item := range items {
		parts := strings.Split(strings.TrimSpace(item), ";")
		if len(parts) == 0 || !scopedMediaRange(strings.TrimSpace(parts[0])) {
			return false
		}
		for _, param := range parts[1:] {
			param = strings.TrimSpace(param)
			key, value, ok := strings.Cut(param, "=")
			if !ok || key == "" || value == "" || len(key) > 32 || len(value) > 32 {
				return false
			}
			for i := 0; i < len(key); i++ {
				if !scopedHeaderTokenChar(key[i]) {
					return false
				}
			}
			for i := 0; i < len(value); i++ {
				if !scopedHeaderTokenChar(value[i]) {
					return false
				}
			}
		}
	}
	return true
}

func scopedCacheControlHeader(v string) bool {
	if !scopedASCIIPrintable(v, 256) {
		return false
	}
	items := strings.Split(v, ",")
	if len(items) == 0 || len(items) > 16 {
		return false
	}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || len(item) > 96 {
			return false
		}
		key, value, hasValue := strings.Cut(item, "=")
		if key == "" || !scopedEncodingToken(key) {
			return false
		}
		if hasValue {
			if value == "" || len(value) > 64 || !scopedEncodingToken(value) {
				return false
			}
		}
	}
	return true
}

func scopedServerHeader(v string) bool {
	if !scopedASCIIPrintable(v, 128) {
		return false
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		if strings.IndexByte(" ._()/+-", c) < 0 {
			return false
		}
	}
	return true
}

func scopedUserAgentHeader(v string) bool {
	if !scopedASCIIPrintable(v, 256) {
		return false
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		if strings.IndexByte(` .,;:()/_@+-[]=`, c) < 0 {
			return false
		}
	}
	return true
}

func scopedFlagListHeader(v string) bool {
	if !scopedASCIIPrintable(v, 256) {
		return false
	}
	fields := strings.Split(v, ",")
	if len(fields) == 0 || len(fields) > 32 {
		return false
	}
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field == "" || len(field) > 64 {
			return false
		}
		for i := 0; i < len(field); i++ {
			c := field[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
				continue
			}
			if strings.IndexByte("_.:-", c) < 0 {
				return false
			}
		}
	}
	return true
}

func scopedTokenHeader(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.ContainsRune("!#$%&'*+-.^_`|~:/", rune(c)) {
			continue
		}
		return false
	}
	return true
}

func scopedDigitsHeader(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

func scopedVersionDateHeader(v string) bool {
	if len(v) != 10 || v[4] != '-' || v[7] != '-' {
		return false
	}
	for i, c := range []byte(v) {
		if i == 4 || i == 7 {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func scopedHTTPDateHeader(v string) bool {
	_, err := http.ParseTime(v)
	return err == nil
}

func scopedMediaTypeHeader(v string) bool {
	if !scopedPrintableHeader(v) {
		return false
	}
	_, _, err := mime.ParseMediaType(v)
	return err == nil
}

func scopedRetryAfterHeader(v string) bool {
	return scopedDigitsHeader(v) || scopedHTTPDateHeader(v)
}

func scopedBoolHeader(v string) bool {
	return strings.EqualFold(v, "true") || strings.EqualFold(v, "false")
}

var scopedTurnMetadataKeys = map[string]struct{}{
	"installation_id":         {},
	"session_id":              {},
	"thread_id":               {},
	"turn_id":                 {},
	"window_id":               {},
	"prompt_cache_key":        {},
	"request_kind":            {},
	"thread_source":           {},
	"sandbox":                 {},
	"turn_started_at_unix_ms": {},
	"timestamp":               {},
	"originator":              {},
}

func scopedTurnMetadataString(raw json.RawMessage) bool {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return false
	}
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		if strings.IndexByte("._:@/+-", c) < 0 {
			return false
		}
	}
	return true
}

func scopedTurnMetadataHeader(v string) bool {
	trimmed := strings.TrimSpace(v)
	if len(trimmed) < 2 || len(trimmed) > 512 || !scopedASCIIPrintable(trimmed, 512) {
		return false
	}
	if trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' || !json.Valid([]byte(trimmed)) || scopedJSONObjectHasDuplicateKeys(trimmed) {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &fields); err != nil || len(fields) == 0 || len(fields) > 16 {
		return false
	}
	for key, raw := range fields {
		if _, ok := scopedTurnMetadataKeys[key]; !ok {
			return false
		}
		value := strings.TrimSpace(string(raw))
		switch {
		case value == "true" || value == "false":
		case len(value) >= 2 && value[0] == '"':
			if !scopedTurnMetadataString(raw) {
				return false
			}
		case scopedDigitsHeader(value) && len(value) <= 20:
		default:
			return false
		}
	}
	return true
}
