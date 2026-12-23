package relay

import (
	"cmp"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
)

type clientErrorScope struct {
	RequestModel string
	Secrets      []string
	Terms        []string
	// RequestID 是本请求持久日志行的 ID（字符串）：统一报错时写进响应头与错误文案，
	// 客户端据此能直接查到同一条日志行。空串 = 调用方拿不到 ID，不附。
	RequestID string
}

// Terms without this marker are upstream model aliases. Channel and host labels
// have no public equivalent and must be removed rather than renamed.
const privateRouteTerm = "\x00"

func appendAttemptTerms(terms []string, channel *dbmodel.Channel, requested, candidate string) []string {
	if channel == nil {
		return terms
	}
	if channel.Name != "" {
		terms = append(terms, privateRouteTerm+channel.Name)
	}
	// Redaction terms only: never feed a candidate lookup back into routing.
	fromRequest, _ := dbmodel.ModelMappingLookup(channel.ModelMapping, requested)
	fromCandidate, _ := dbmodel.ModelMappingLookup(channel.ModelMapping, candidate)
	for _, name := range []string{fromRequest, fromCandidate, candidate} {
		if name != "" && name != requested {
			terms = append(terms, name)
		}
	}
	for _, base := range channel.BaseUrls {
		if u, err := url.Parse(base.URL); err == nil && u.Hostname() != "" {
			terms = append(terms, privateRouteTerm+u.Hostname())
		}
	}
	return terms
}

var (
	clientCodeShape   = regexp.MustCompile("^[a-z0-9_.-]{1,64}$")
	clientVendor      = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:openai|anthropic|claude|gpt|gemini|google|vertex|bedrock|azure|deepseek|qwen|kimi|moonshot|zhipu|glm|xai|grok|meta|llama|muse|mistral|openrouter|baidu|volc)(?:[^a-z]|$)`)
	clientCredential  = regexp.MustCompile(`(?i)\b(sk-|aiza|bearer\s+[\w.-]|(?:api[-_ ]?key|token|secret|password|authorization)\s*[:=])`)
	clientNetwork     = regexp.MustCompile(`(?i)(?:https?|wss?|grpc)://|\b(?:dial|read|write)\s+(?:tcp|udp|unix)|\blookup\s+\S+|\b(?:\d{1,3}\.){3}\d{1,3}\b|(?:[a-f0-9]{0,4}:){2,}[a-f0-9]+|\b[a-f0-9]{1,4}::|(?:[a-z0-9-]+\.)+(?:com|net|org|io|ai|dev|cn|co|cloud|app|local|internal|invalid|example|test)\b|(?:[\w-]+\.)+[\w-]+:\d+\b|\blocalhost\b`)
	clientErrorPrefix = regexp.MustCompile(`(?i)^\s*(?:(?:failed to transform stream event|(?:anthropic|responses|openai|gemini|chat|upstream) stream (?:error|failed)|upstream error|failed to send request|error):\s*){1,8}`)
)

func safeClientErrorType(typ string, status int) string {
	switch typ {
	case "invalid_request_error", "authentication_error", "permission_error", "not_found_error",
		"rate_limit_error", "api_error", "overloaded_error", "insufficient_quota", "server_error":
		return typ
	}
	if status >= 400 && status < 500 {
		return "invalid_request_error"
	}
	return "api_error"
}

func safeClientErrorCode(code, typ string, s clientErrorScope) string {
	if !clientCodeShape.MatchString(code) {
		return typ
	}
	if _, ok := errorjudge.StructuredPolicyDenial(errorjudge.Evidence{Code: code}); ok ||
		slices.Contains(errorjudge.RequestFaultCodes, code) || strings.HasPrefix(code, "moxia_") {
		return code
	}
	if clientVendor.MatchString(code) || clientCredential.MatchString(code) || clientNetwork.MatchString(code) ||
		clientSafeUpstreamMessage(code, s.Secrets...) != code {
		return typ
	}
	for _, term := range s.Terms {
		if term = strings.TrimPrefix(term, privateRouteTerm); term != "" && strings.EqualFold(code, term) {
			return typ
		}
	}
	return code
}

func modelTokenByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '-' || b == '_' || b == '/' || b == '.'
}

// Literal replacement only at token boundaries: never turn "alias-2" into "alias".
func replaceClientTerm(text, term, replacement string) string {
	if term == "" {
		return text
	}
	var out strings.Builder
	start := 0
	for offset := 0; offset < len(text); {
		pos := strings.Index(text[offset:], term)
		if pos < 0 {
			break
		}
		pos += offset
		end := pos + len(term)
		offset = end
		if pos > 0 && modelTokenByte(text[pos-1]) {
			continue
		}
		if end < len(text) && modelTokenByte(text[end]) &&
			!(text[end] == '.' && (end+1 == len(text) || !modelTokenByte(text[end+1]))) {
			continue
		}
		out.WriteString(text[start:pos])
		out.WriteString(replacement)
		start = end
	}
	if start == 0 {
		return text
	}
	return out.String() + text[start:]
}

func sanitizeClientErrorText(raw string, s clientErrorScope) (string, bool) {
	text := clientSafeUpstreamMessage(raw, s.Secrets...)
	// NUL cannot come from the diagnostic; restore only the client's own alias.
	text = strings.ReplaceAll(text, "\x00", "")
	const alias = "\x00"
	text = replaceClientTerm(text, s.RequestModel, alias)
	terms := slices.Clone(s.Terms)
	slices.SortStableFunc(terms, func(a, b string) int {
		return cmp.Compare(len(strings.TrimPrefix(b, privateRouteTerm)), len(strings.TrimPrefix(a, privateRouteTerm)))
	})
	for _, term := range terms {
		if label, private := strings.CutPrefix(term, privateRouteTerm); private {
			text = replaceClientTerm(text, label, "")
		} else {
			text = replaceClientTerm(text, term, alias)
		}
	}
	if clientNetwork.MatchString(text) {
		return "upstream connection failed", true
	}
	text = clientErrorPrefix.ReplaceAllString(text, "")
	if s.RequestModel != "" && (clientVendor.MatchString(text) || clientCredential.MatchString(text) || clientErrorPrefix.MatchString(text)) {
		return "", false
	}
	text = strings.ReplaceAll(text, alias, s.RequestModel)
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > 512 {
		text = string(runes[:512])
	}
	return text, text != ""
}
