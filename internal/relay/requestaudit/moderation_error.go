package requestaudit

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// moderation_error.go — 上游非 200 时的那句明细。
//
// 原来只回 moderations upstream status %d，页面与日志看不出上游到底拒了什么
// （invalid_image_url 与 rate_limit_exceeded 的处理完全不同）。这里从返回体里抠出
// code/message 拼一句可读的话，并把它当作**不可信外部文本**处理：URL 换成 [url]、各种
// 凭据形状打码、非 UTF-8 字节清洗、空白折叠成单行，最后压到 240 字节以内。
// 前缀「moderations upstream status %d」保持不变（页面按它匹配）。

const (
	moderationErrorDetailMaxBytes = 240
	moderationErrorDetailEllipsis = "…"
)

// moderationSecretPatterns 是明细里必须打码的凭据形状，按顺序逐个替换：Bearer 头、
// sk-/AIza 前缀的 key、任意 >=32 字符的 base64/hex 长串（key、签名、token 的通用形状）、
// URL，以及 key=value 形式的取值。
var moderationSecretPatterns = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)bearer\s+\S+`), "Bearer [redacted]"},
	{regexp.MustCompile(`sk-[A-Za-z0-9_-]{8,}`), "[redacted]"},
	{regexp.MustCompile(`AIza[0-9A-Za-z_-]{20,}`), "[redacted]"},
	{regexp.MustCompile(`[A-Za-z0-9_\-+/=]{32,}`), "[redacted]"},
	{regexp.MustCompile(`https?://\S+`), "[url]"},
	{regexp.MustCompile(`(?i)(api[_-]?key|key|token|secret|password)=\S+`), "${1}=[redacted]"},
}

// moderationErrorDetail 从上游非 200 的返回体里取一句可读明细。JSON 取 error.code/
// error.message（无 code 退 error.type，另认顶层字符串 error 与顶层 message/detail）；
// 非 JSON 取正文本身，但 HTML 错误页整页都是标记、没有可读明细，返回空串（调用方保留
// 原来的纯状态码文案）。
func moderationErrorDetail(data []byte) string {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return ""
	}
	text := moderationErrorJSONDetail(trimmed)
	if text == "" {
		if trimmed[0] == '<' {
			return ""
		}
		text = string(trimmed)
	}
	return moderationErrorSummary(text)
}

// moderationErrorJSONDetail 从 JSON 错误体里取 code/message；取不到返回空串。
func moderationErrorJSONDetail(data []byte) string {
	var root map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&root); err != nil || root == nil {
		return ""
	}
	code, message := moderationErrorFields(root)
	switch {
	case code != "" && message != "":
		return code + ": " + message
	case code != "":
		return code
	}
	return message
}

// moderationErrorFields 取 code 与 message：error 对象里的 code（无则退 type）与 message，
// 或顶层字符串 error、顶层 message/detail。
func moderationErrorFields(root map[string]any) (code, message string) {
	if inner, ok := root["error"].(map[string]any); ok {
		code = moderationErrorScalar(inner["code"])
		if code == "" {
			code = moderationErrorScalar(inner["type"])
		}
		message = moderationErrorScalar(inner["message"])
	}
	if message == "" {
		message = moderationErrorScalar(root["error"])
	}
	if message == "" {
		message = moderationErrorScalar(root["message"])
	}
	if message == "" {
		message = moderationErrorScalar(root["detail"])
	}
	return code, message
}

// moderationErrorScalar 取一个 code/type/message 字段：字符串原样（去空白），数字码照
// json.Number 的原文（例如 {"code":400123}）。
func moderationErrorScalar(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	}
	return ""
}

// moderationErrorSummary 把明细压成单行：先清洗成合法 UTF-8，再打码，然后折叠所有空白，
// 最后截到 240 字节以内（末尾省略号也算在预算里）。
func moderationErrorSummary(text string) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	text = moderationScrub(text)
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	return moderationErrorTruncate(text)
}

// moderationScrub 把明细里的 URL 与凭据形状替换成 [url] / [redacted]。
func moderationScrub(text string) string {
	for _, scrub := range moderationSecretPatterns {
		text = scrub.pattern.ReplaceAllString(text, scrub.replacement)
	}
	return text
}

// moderationErrorTruncate 截到 240 字节以内（末尾省略号也算在预算里），只去掉被预算
// 切开的那个 UTF-8 符号。
func moderationErrorTruncate(text string) string {
	raw := []byte(text)
	if len(raw) <= moderationErrorDetailMaxBytes {
		return text
	}
	cut := moderationErrorDetailMaxBytes - len(moderationErrorDetailEllipsis)
	for cut > 0 && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	return string(raw[:cut]) + moderationErrorDetailEllipsis
}
