package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xredact"
)

const upstreamErrorBodyLimit = 16 * 1024
const statusClientClosedRequest = 499

type upstreamError struct {
	statusCode    int // actual upstream HTTP status, before relay classification
	policyDenial  bool
	code          string
	strategy      string
	message       string
	body          string
	retryAfter    time.Duration
	hasRetryAfter bool
}

func newUpstreamError(statusCode int, body []byte) *upstreamError {
	providerCode, providerType := upstreamErrorFields(body)
	code := upstreamErrorCode(statusCode)
	strategy := "preserve_status_sanitize_body"
	if normalizeErrorCode(firstNonEmpty(providerCode, providerType)) != "" {
		strategy = "preserve_status_sanitize_body_provider_code_observed"
	}
	policyDenial := false
	// Preserve the transport status on the attempt; the relay classification is a refusal.
	if denial, ok := errorjudge.StructuredPolicyDenial(errorjudge.Evidence{Code: providerCode, Type: providerType}); ok &&
		(statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || (statusCode >= 400 && statusCode < 500 && statusCode != 401 && statusCode != 429)) {
		policyDenial = true
		code = denial
		strategy = fmt.Sprintf("structured_policy_denial;upstream_http_status=%d", statusCode)
	}
	// Some relays flatten a provider enum into an error message. Stop THIS
	// dispatch, but never promote prose to cross-request replay evidence.
	if !policyDenial && (statusCode == 502 || statusCode == 503) && mentionsProhibitedContent(body) {
		policyDenial, code = true, "content_policy_violation"
		strategy = fmt.Sprintf("provider_policy_marker;upstream_http_status=%d", statusCode)
	}
	message := fmt.Sprintf("Upstream request failed (status %d, code %s).", statusCode, code)
	return &upstreamError{
		statusCode:   statusCode,
		policyDenial: policyDenial,
		code:         code,
		strategy:     strategy,
		message:      message,
		body:         string(body),
	}
}

func (e *upstreamError) Error() string {
	return e.message
}

func (e *upstreamError) StatusCode() int {
	if e.policyDenial && e.statusCode >= 500 {
		return http.StatusForbidden
	}
	return e.statusCode
}

func (e *upstreamError) ErrorCode() string {
	return e.code
}

func (e *upstreamError) Strategy() string {
	return e.strategy
}

func (e *upstreamError) Body() string {
	return e.body
}

// DetailedMessage is for admin-only audit; clients use the separate redacted projection.
// exactSecrets 是本次 attempt 实际用过的渠道凭据原文（attemptSecretValues）：上游原文回显
// 到诊断文本时必须先精确替换掉它们（B01）。不传 = 只做形状兜底。
func (e *upstreamError) DetailedMessage(exactSecrets ...string) string {
	if e == nil {
		return ""
	}
	detail := upstreamBodySummary(e.body, exactSecrets...)
	if detail == "" {
		return e.message
	}
	return e.message + " upstream said: " + detail
}

// auditErrorMessage 返回落管理员审计/渠道 attempt 的失败说明。上游错误折入真实上游原因，
// 其余错误用自身文案；exactSecrets 只应包含**渠道自己的**上游凭据（key / base URL / host）,
// 用户请求内容里的密钥不属于这里的输入，也不允许在这里被改动。
func auditErrorMessage(err error, exactSecrets ...string) string {
	if err == nil {
		return ""
	}
	var upErr *upstreamError
	if errors.As(err, &upErr) && upErr != nil {
		return upErr.DetailedMessage(exactSecrets...)
	}
	return loggedFailureMessage(err, exactSecrets)
}

// A 429 or 5xx confirms an HTTP response, not whether the upstream ran the request.
func attemptAuditMessage(upstreamResponded bool, status int, err error, exactSecrets ...string) string {
	msg := auditErrorMessage(err, exactSecrets...)
	if !upstreamResponded {
		return msg
	}
	var note string
	switch {
	case status == http.StatusTooManyRequests || (status >= 500 && status < 600):
		note = "upstream HTTP response received; execution unknown"
	case status >= 400 && status < 500:
		note = "upstream rejected this request (the request was not run upstream)"
	default:
		note = "upstream had already answered: this request was executed upstream before the relay moved on"
	}
	if msg == "" {
		return note
	}
	return msg + " (" + note + ")"
}

// carriesUpstreamStatus reports whether err came from an upstream response, i.e. it has a real
// HTTP status the caller should see rather than a locally generated gateway label.
func carriesUpstreamStatus(err error) bool {
	if err == nil {
		return false
	}
	status, _, _, ok := upstreamErrorDetails(err)
	return ok && status >= 400 && status < 600
}

func upstreamErrorDetails(err error) (status int, code string, strategy string, ok bool) {
	var upErr *upstreamError
	if !errors.As(err, &upErr) {
		return 0, "", "", false
	}
	return upErr.StatusCode(), upErr.ErrorCode(), configuredUpstreamErrorStrategy(upErr.Strategy()), true
}

type localRelayError struct {
	status   int
	code     string
	strategy string
	message  string
	cause    error
	// retryAfter, when > 0, is the earliest moment a held candidate becomes routable
	// again; it becomes the response's Retry-After.
	retryAfter time.Duration
}

func (e *localRelayError) Error() string {
	if e == nil {
		return ""
	}
	return e.message
}

func (e *localRelayError) Unwrap() error { return e.cause }

func localRelayErrorDetails(err error) (status int, code string, strategy string, ok bool) {
	var localErr *localRelayError
	if !errors.As(err, &localErr) || localErr == nil {
		return 0, "", "", false
	}
	return localErr.status, localErr.code, localErr.strategy, true
}

// Typed pre-content deadline evidence; the existing Error string is unchanged.
type firstTokenTimeoutError struct{ seconds int }

func (e *firstTokenTimeoutError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("first token timeout (%ds)", e.seconds)
}

// newFirstTokenTimeoutError builds the pre-content deadline failure. Every producer of
// that deadline (handleStreamResponse, the non-stream aggregation path, images.go)
// returns this one type so the referee has a single, protocol-independent signal.
func newFirstTokenTimeoutError(seconds int) error {
	return &firstTokenTimeoutError{seconds: seconds}
}

// isFirstTokenTimeoutError reports whether err (possibly wrapped) is that deadline.
func isFirstTokenTimeoutError(err error) bool {
	var ftErr *firstTokenTimeoutError
	return errors.As(err, &ftErr) && ftErr != nil
}

func clientAbortErrorDetails(err error) (status int, code string, strategy string, ok bool) {
	if err == nil {
		return 0, "", "", false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "moxia_client_timeout", "client_timeout;upstream_forwarded=true;breaker_counted=false", true
	}
	if errors.Is(err, context.Canceled) {
		return statusClientClosedRequest, "moxia_client_canceled", "client_canceled;upstream_forwarded=true;breaker_counted=false", true
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "client disconnected") || strings.Contains(msg, "context canceled") {
		return statusClientClosedRequest, "moxia_client_canceled", "client_canceled;upstream_forwarded=true;breaker_counted=false", true
	}
	if strings.Contains(msg, "context deadline exceeded") {
		return http.StatusGatewayTimeout, "moxia_client_timeout", "client_timeout;upstream_forwarded=true;breaker_counted=false", true
	}
	return 0, "", "", false
}

func relayErrorDetails(err error) (status int, code string, strategy string, ok bool) {
	var clientReqErr *transformerModel.ClientRequestError
	if errors.As(err, &clientReqErr) && clientReqErr != nil {
		status := clientReqErr.StatusCode
		if status < 400 || status >= 600 {
			status = http.StatusBadRequest
		}
		code := clientReqErr.Code
		if code == "" {
			code = "invalid_request_error"
		}
		return status, code, "local_request_contract;upstream_forwarded=false", true
	}
	if status, code, strategy, ok := upstreamErrorDetails(err); ok {
		return status, code, strategy, true
	}
	if status, code, strategy, ok := localRelayErrorDetails(err); ok {
		return status, code, strategy, true
	}
	if status, code, strategy, ok := clientAbortErrorDetails(err); ok {
		return status, code, strategy, true
	}
	return 0, "", "", false
}

func attemptStatusCode(statusCode int, err error) int {
	if statusCode != 0 {
		return statusCode
	}
	if status, _, _, ok := relayErrorDetails(err); ok {
		return status
	}
	return statusCode
}

func relayErrorResponse(err error, secrets ...string) (int, string, string) {
	status, _, code, message := relayErrorResponseFor(err, clientErrorScope{Secrets: secrets})
	return status, code, message
}

// localErrorPublicMessage returns the user-facing message for an octopus-internal
// (route-selection / all-channels-failed) error. The underlying error message carries
// internal routing detail (channel names, circuit/cooldown state) that must never reach
// the caller. Honour the admin custom message when configured so every error surface
// (upstream + local) reads the same; otherwise return a clean generic. The detailed
// message stays in the admin audit log and per-attempt records.
func localErrorPublicMessage(defaultMsg string) string {
	if upstreamErrorBodyMode() == "custom_message" {
		if m := upstreamErrorCustomMessage(); m != "" {
			return m
		}
	}
	return defaultMsg
}

func routeSelectionErrorFromAttempts(attempts []dbmodel.ChannelAttempt) error {
	if len(attempts) == 0 {
		return &localRelayError{
			status:   http.StatusServiceUnavailable,
			code:     "moxia_no_available_channel",
			strategy: "local_route_selection;reason=no_candidates;upstream_forwarded=false",
			message:  "no available channel",
		}
	}
	last := attempts[len(attempts)-1]
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].ChannelID != 0 || attempts[i].ChannelName != "" {
			last = attempts[i]
			break
		}
	}
	reason := "no_available_channel"
	code := "moxia_no_available_channel"
	if last.Status == dbmodel.AttemptCircuitBreak {
		reason = "circuit_break"
		code = "moxia_channel_circuit_open"
	} else if last.Status == dbmodel.AttemptSkipped {
		reason = "skipped"
	}
	detail := strings.TrimSpace(last.Msg)
	if detail == "" {
		detail = reason
	}
	channel := strings.TrimSpace(last.ChannelName)
	if channel == "" {
		channel = fmt.Sprintf("#%d", last.ChannelID)
	}
	return &localRelayError{
		status:     http.StatusServiceUnavailable,
		code:       code,
		strategy:   fmt.Sprintf("local_route_selection;reason=%s;upstream_forwarded=false", reason),
		message:    fmt.Sprintf("no available channel: %s (%s)", channel, detail),
		retryAfter: earliestCircuitRetryAfter(attempts),
	}
}

// earliestCircuitRetryAfter returns the shortest remaining breaker cooldown among the
// attempts, but only when every routed attempt was a breaker skip: if any candidate was
// dropped for another reason, waiting out a cooldown is not known to help.
func earliestCircuitRetryAfter(attempts []dbmodel.ChannelAttempt) time.Duration {
	var earliest time.Duration
	for _, attempt := range attempts {
		if attempt.ChannelID == 0 && attempt.ChannelName == "" {
			continue
		}
		if attempt.Status != dbmodel.AttemptCircuitBreak || attempt.RetryAfter <= 0 {
			return 0
		}
		if earliest == 0 || attempt.RetryAfter < earliest {
			earliest = attempt.RetryAfter
		}
	}
	return earliest
}

func configuredUpstreamErrorStrategy(base string) string {
	return fmt.Sprintf("%s;status_passthrough=%t;body_mode=%s;public_code=%s", base, upstreamErrorStatusPassthrough(), upstreamErrorBodyMode(), upstreamErrorPublicCode(""))
}

func upstreamErrorStatusPassthrough() bool {
	value, err := op.SettingGetString(dbmodel.SettingKeyUpstreamErrorStatusPass)
	if err != nil {
		return false
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false
	}
	return enabled
}

// upstreamErrorBodyMode 只负责读设置；档位判定在 resolveUpstreamErrorBodyMode（可表驱动验收）。
func upstreamErrorBodyMode() string {
	value, err := op.SettingGetString(dbmodel.SettingKeyUpstreamErrorBodyMode)
	return resolveUpstreamErrorBodyMode(value, err)
}

func upstreamErrorCustomMessage() string {
	value, err := op.SettingGetString(dbmodel.SettingKeyUpstreamErrorCustom)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func upstreamErrorPublicCode(fallback string) string {
	value, err := op.SettingGetString(dbmodel.SettingKeyUpstreamErrorPublicCode)
	if err != nil {
		return fallback
	}
	code := normalizeErrorCode(value)
	if code == "" {
		return fallback
	}
	return code
}

func errSafeMessage(err error) string {
	var upErr *upstreamError
	if errors.As(err, &upErr) {
		return upErr.Error()
	}
	if err == nil {
		return ""
	}
	// pack-1128：本地一律原样（用户 11-28 拍板）；回下游的打码在唯一出口
	// clientSafeUpstreamMessage 统一做（pack-1128 审查 P5：拆除恒等打码机件）。
	// 上游响应/传输错误派生的是另一条路：attempts.msg / 调试详情走 auditErrorMessage /
	// adminSafeUpstreamText，只遮蔽渠道凭据（B01）。
	return err.Error()
}

// clientSafeUpstreamText 是返回下游客户端报错文本专用的形状打码：上游报错/传输错误里可能带
// 平台自己的上游 key（URL ?key=…、sk-… 等），回下游前必须打码，否则等于把密钥发给终端用户。
func clientSafeUpstreamText(s string) string {
	return xredact.Secrets(xredact.URLSecrets(s))
}

// upstreamTextWithExactSecrets 是 clientSafeUpstreamMessage / adminSafeUpstreamText 的
// 共同实现：先做精确替换——本次 attempt 实际用的渠道 key 与渠道 base URL/host 原文换成
// [已省略]（硬保证，不靠猜格式）；再跑 xredact 兜住 AIza/sk-/Bearer/AKIA/?key= 等形状。
func upstreamTextWithExactSecrets(msg string, exactSecrets ...string) string {
	if msg == "" {
		return msg
	}
	out := msg
	for _, secret := range exactSecrets {
		if len(secret) < 4 {
			continue
		}
		out = strings.ReplaceAll(out, secret, "[已省略]")
	}
	return clientSafeUpstreamText(out)
}

// clientSafeUpstreamMessage 是所有返回下游客户端报错文本的唯一出口（Hark 00:3x 决策，
// 参考 new-api relaykit/types/error.go 的 MaskSensitiveInfo 与 claude-code-hub client-error-message.ts）。
func clientSafeUpstreamMessage(msg string, exactSecrets ...string) string {
	return upstreamTextWithExactSecrets(msg, exactSecrets...)
}

// attemptSecretValues 收集一次尝试实际使用的敏感原文：渠道 key 本体、渠道各 base URL
// 原文及其 host。供 clientSafeUpstreamMessage 精确替换。
func attemptSecretValues(channel *dbmodel.Channel, keyMaterial string) []string {
	out := make([]string, 0, 4)
	if keyMaterial != "" {
		out = append(out, keyMaterial)
	}
	if channel != nil {
		for _, bu := range channel.BaseUrls {
			if bu.URL != "" {
				out = append(out, bu.URL)
				if parsed, err := url.Parse(bu.URL); err == nil && parsed.Host != "" {
					out = append(out, parsed.Host)
				}
			}
		}
	}
	return out
}

// clientSafeMessage 与 errSafeMessage 同样的抽取口径，但结果过 clientSafeUpstreamText。
func clientSafeMessage(err error) string {
	var upErr *upstreamError
	if errors.As(err, &upErr) && upErr != nil {
		return clientSafeUpstreamText(upErr.Error())
	}
	if err == nil {
		return ""
	}
	return clientSafeUpstreamText(err.Error())
}

func isClientAbortError(err error) bool {
	_, _, _, ok := clientAbortErrorDetails(err)
	return ok
}

func extractUpstreamErrorCode(body []byte) string {
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return ""
	}
	detail, _ := root["error"].(map[string]any)
	return firstNonEmpty(stringValue(root["code"]), stringValue(detail["code"]), stringValue(detail["type"]))
}

// Translate only documented structured provider fields, never prompt text, prose or a bare 5xx.
func upstreamErrorFields(body []byte) (code, typ string) {
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return "", ""
	}
	detail, _ := root["error"].(map[string]any)
	code = firstNonEmpty(stringValue(detail["code"]), stringValue(root["code"]))
	typ = firstNonEmpty(stringValue(detail["type"]), stringValue(root["type"]))
	for _, obj := range []map[string]any{detail, root} {
		feedback, _ := obj["promptFeedback"].(map[string]any)
		for _, v := range []any{obj["code"], obj["type"], obj["reason"], obj["status"], feedback["blockReason"]} {
			if prohibitedContentReason(v) {
				return "content_policy_violation", typ
			}
		}
		candidates, _ := obj["candidates"].([]any)
		for _, candidate := range candidates {
			entry, _ := candidate.(map[string]any)
			if prohibitedContentReason(entry["finishReason"]) {
				return "content_policy_violation", typ
			}
		}
	}
	return code, typ
}

func prohibitedContentReason(v any) bool {
	switch strings.ToUpper(stringValue(v)) {
	case "PROHIBITED_CONTENT", "IMAGE_PROHIBITED_CONTENT":
		return true
	}
	return false
}

func mentionsProhibitedContent(body []byte) bool {
	msg := extractUpstreamErrorMessage(body)
	for _, token := range strings.FieldsFunc(msg, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }) {
		if prohibitedContentReason(token) {
			return true
		}
	}
	return false
}

func stringValue(value any) string {
	if s, ok := value.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// Extract only a provider error message, never process arbitrary prompt fields.
func extractUpstreamErrorMessage(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return ""
	}
	m, ok := root.(map[string]any)
	if !ok {
		return ""
	}
	if msg := stringValue(m["message"]); msg != "" {
		return msg
	}
	switch e := m["error"].(type) {
	case string:
		if s := strings.TrimSpace(e); s != "" {
			return s
		}
	case map[string]any:
		if msg := stringValue(e["message"]); msg != "" {
			return msg
		}
	}
	return stringValue(m["detail"])
}

// upstreamBodySummary turns a raw upstream error body into a short, secret-free,
// single-line reason fit for the admin audit log. Prefers the parsed message,
// falls back to a trimmed raw snippet, redacts the channel's own credentials
// (exact values + credential shapes), collapses whitespace and caps length (by
// rune so multibyte text is never cut mid-character).
func upstreamBodySummary(body string, exactSecrets ...string) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return ""
	}
	msg := extractUpstreamErrorMessage([]byte(trimmed))
	if msg == "" {
		msg = trimmed
	}
	// B01：只对**上游侧**文本做凭据遮蔽；用户请求体/提示词不经过这里。
	msg = strings.Join(strings.Fields(adminSafeUpstreamText(msg, exactSecrets...)), " ")
	const maxRunes = 400
	if r := []rune(msg); len(r) > maxRunes {
		msg = string(r[:maxRunes]) + "…"
	}
	return msg
}

func normalizeErrorCode(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range code {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			b.WriteRune(unicode.ToLower(r))
		}
		if b.Len() >= 80 {
			break
		}
	}
	return strings.Trim(b.String(), "._-")
}

func upstreamErrorCode(statusCode int) string {
	switch {
	case statusCode == http.StatusTooManyRequests:
		return "moxia_upstream_rate_limited"
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		return "moxia_upstream_auth_failed"
	case statusCode == http.StatusBadRequest:
		return "moxia_upstream_bad_request"
	case statusCode >= 500:
		return "moxia_upstream_unavailable"
	default:
		return "moxia_upstream_non_2xx"
	}
}

// matchContextWindowText reports whether text (already lowercased and trimmed)
// describes a context-window / token-limit exceeded error. It covers every
// upstream octopus actually proxies:
//   - OpenAI / DeepSeek / GLM: code "context_length_exceeded" / "context_too_large",
//     or message "maximum context length ...";
//   - native Anthropic (octopus keeps claude's shape): "prompt is too long: 201015
//     tokens > 200000 maximum" — note this contains NEITHER "context window" NOR
//     "context length", so it needs its own signal or the主力 claude is missed;
//   - Gemini: "The input token count (X) exceeds the maximum number of tokens ...".
//
// Kept deliberately specific (strong code signals first, then message phrases that
// pair a context/token noun with an "exceeded" verb) so an ordinary 400 that merely
// mentions "context" is not misclassified.
func matchContextWindowText(lower string) bool {
	if lower == "" {
		return false
	}
	// OpenAI / DeepSeek / GLM strong signals (code field or canonical message).
	if strings.Contains(lower, "context_length_exceeded") || strings.Contains(lower, "context_too_large") {
		return true
	}
	if strings.Contains(lower, "maximum context length") || strings.Contains(lower, "max context length") {
		return true
	}
	// Native Anthropic canonical phrase.
	if strings.Contains(lower, "prompt is too long") {
		return true
	}
	hasExceeded := strings.Contains(lower, "exceed") ||
		strings.Contains(lower, "too large") ||
		strings.Contains(lower, "too long")
	if !hasExceeded {
		return false
	}
	if strings.Contains(lower, "context window") || strings.Contains(lower, "context length") {
		return true
	}
	// Gemini token-count phrasing.
	if strings.Contains(lower, "input token count") || strings.Contains(lower, "number of tokens") {
		return true
	}
	// Generic: an explicit token-limit phrasing that also mentions context.
	return strings.Contains(lower, "token limit") && strings.Contains(lower, "context")
}

// isContextWindowError reports whether err is an upstream 400 caused by the request
// exceeding the model's context-window / token limit. Such errors are deterministic:
// no other channel or key will accept the same oversized payload, so callers skip
// cross-channel failover and circuit-breaker accounting and surface the 400 to the
// client instead of masking it as a 502. Gated on statusCode==400 so a 5xx/429 body
// that happens to contain "context" is never misread.
func isContextWindowError(err error) bool {
	var upErr *upstreamError
	if !errors.As(err, &upErr) || upErr == nil {
		return false
	}
	if upErr.statusCode != http.StatusBadRequest {
		return false
	}
	body := []byte(upErr.body)
	for _, candidate := range []string{
		extractUpstreamErrorMessage(body),
		extractUpstreamErrorCode(body),
		upErr.body,
	} {
		if matchContextWindowText(strings.ToLower(strings.TrimSpace(candidate))) {
			return true
		}
	}
	return false
}

// matchTransientCapacityText reports whether text (already lowercased and trimmed)
// carries GENERIC transient-capacity evidence — universal capacity / rate-limit /
// overload / temporary / throttling / busy / unavailable phrasing that says "the
// channel is at capacity right now but could serve this request later". This is
// deliberately NOT a vendor copybook: no provider names, no model names, no
// provider-specific error-code strings — only generic vocabulary any upstream uses
// for momentary capacity state. There is deliberately NO bare "retry" marker:
// deterministic advisories routinely say "please retry with a different model",
// and bare "retry" (or "please retry") would misread such routing advice as
// transient capacity (the exact mis-rescue this predicate exists to prevent). Only
// compound forms that express a temporary state ("retry later", "try again") are
// evidence.
func matchTransientCapacityText(lower string) bool {
	if lower == "" {
		return false
	}
	switch {
	case strings.Contains(lower, "capacity"),
		strings.Contains(lower, "rate limit"),
		strings.Contains(lower, "rate_limit"),
		strings.Contains(lower, "too many requests"),
		strings.Contains(lower, "overload"),
		strings.Contains(lower, "temporarily"),
		strings.Contains(lower, "temporary"),
		strings.Contains(lower, "retry later"),
		strings.Contains(lower, "try again"),
		strings.Contains(lower, "busy"),
		strings.Contains(lower, "unavailable"),
		strings.Contains(lower, "throttl"):
		return true
	}
	return false
}

// isTransientCapacityUpstreamError reports whether an upstream 400/422 body carries
// generic transient-capacity evidence (see matchTransientCapacityText) instead of a
// deterministic request-shape rejection. Some gateways answer a momentary capacity
// squeeze with a bare 400 whose payload says "capacity" / "overloaded" / "rate
// limit" rather than a 429/5xx; such an error is transient — another channel (or the
// same one later) may well serve the request — so it is eligible for intervention
// rescue instead of fast-failing. Deterministic rejections win every tie: a body that
// is request-invalid or a context-window overflow is NEVER transient capacity, no
// matter what else it mentions. Gated on 400/422 so 429/5xx bodies keep their own
// (already transient) handling. This predicate only gates rescue eligibility — it
// never touches the relay attempt loop, channel-key rotation, or circuit breaker.
func isTransientCapacityUpstreamError(err error) bool {
	var upErr *upstreamError
	if !errors.As(err, &upErr) || upErr == nil {
		return false
	}
	if upErr.statusCode != http.StatusBadRequest && upErr.statusCode != http.StatusUnprocessableEntity {
		return false
	}
	if isRequestInvalidUpstreamError(err) || isContextWindowError(err) {
		return false
	}
	body := []byte(upErr.body)
	for _, candidate := range []string{
		extractUpstreamErrorMessage(body),
		extractUpstreamErrorCode(body),
		upErr.body,
	} {
		if matchTransientCapacityText(strings.ToLower(strings.TrimSpace(candidate))) {
			return true
		}
	}
	return false
}

// Recognize deterministic request-shape errors, not credential or channel faults.
func isRequestInvalidUpstreamError(err error) bool {
	var upErr *upstreamError
	if !errors.As(err, &upErr) || upErr == nil {
		return false
	}
	if upErr.statusCode != http.StatusBadRequest && upErr.statusCode != http.StatusUnprocessableEntity {
		return false
	}
	body := []byte(upErr.body)
	for _, candidate := range []string{
		extractUpstreamErrorMessage(body),
		extractUpstreamErrorCode(body),
		upErr.body,
	} {
		if matchRequestInvalidText(strings.ToLower(strings.TrimSpace(candidate))) {
			return true
		}
	}
	return false
}

// matchRequestInvalidText detects the canonical "the request body is malformed"
// markers emitted by OpenAI / DeepSeek / Gemini-compatible upstreams. Kept narrow
// so a channel-side failure that merely happens to carry a 4xx (an opaque gateway
// error with no such marker) still counts toward channel health.
func matchRequestInvalidText(lower string) bool {
	if lower == "" {
		return false
	}
	switch {
	case strings.Contains(lower, "invalid_request_error"):
		return true
	case strings.Contains(lower, "invalid_argument"):
		return true
	case strings.Contains(lower, "failed_precondition"):
		return true
	case strings.Contains(lower, "failed to deserialize"):
		// Strict Rust async-openai gateways (ele-deepseek/elysiver) reject a
		// malformed body with "Failed to deserialize the JSON body ...".
		return true
	case strings.Contains(lower, "did not match any variant"):
		// serde untagged-enum error (e.g. ChatCompletionToolChoiceOption).
		return true
	case strings.Contains(lower, "供应难以保证"):
		// 上游策略性停供（"由于 … 模型供应难以保证，上线 … 模型"）。这是一个 400，但语义上
		// 与"参数错"同类：换渠道、等一会儿都不会变，属于确定性拒绝 ⇒ 不重试、原样透传真实
		// 400 与文案。判定按错误体语义而不是状态码，所以凡 400 一律重试或一律不重试都是错的。
		return true
	}
	return false
}

// Deterministic payload refusals are terminal across keys, channels and rescue rounds.
func isDeterministicClientRejection(err error) bool {
	var clientReqErr *transformerModel.ClientRequestError
	if errors.As(err, &clientReqErr) && clientReqErr != nil {
		return true
	}
	if _, code, _, ok := localRelayErrorDetails(err); ok && code == redactBodyTooLargeCode {
		// A body over the redaction scan limit is refused for the same reason no matter
		// which channel is picked (the scan runs before that channel's send), so sweeping
		// channels or starting a rescue round can only waste the client's time:
		// short-circuit to the real 413 instead.
		return true
	}
	if up := upstreamErrorOf(err); up != nil && up.policyDenial {
		return true
	}
	return isContextWindowError(err) || (isRequestInvalidUpstreamError(err) && !isCandidateRotationUpstreamError(upstreamErrorOf(err)))
}

func upstreamErrorOf(err error) *upstreamError {
	var upErr *upstreamError
	if errors.As(err, &upErr) {
		return upErr
	}
	return nil
}

// parseRetryAfter parses an HTTP Retry-After header value, which is either
// delta-seconds (e.g. "30") or an HTTP-date. A negative/zero/invalid value
// reports ok=false so the caller falls back to the default cooldown.
func parseRetryAfter(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs <= 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(value); err == nil {
		if d := time.Until(t); d > 0 {
			return d, true
		}
		return 0, false
	}
	return 0, false
}

// retryAfterFromHeader extracts an upstream-provided cooldown from a response's
// Retry-After header, used to back off a rate-limited channel/key precisely
// instead of guessing a fixed duration.
func retryAfterFromHeader(h http.Header) (time.Duration, bool) {
	if h == nil {
		return 0, false
	}
	return parseRetryAfter(h.Get("Retry-After"))
}

// retryAfterFromError returns the upstream Retry-After cooldown carried by an
// upstreamError, if the upstream provided one.
func retryAfterFromError(err error) (time.Duration, bool) {
	var upErr *upstreamError
	if errors.As(err, &upErr) && upErr != nil && upErr.hasRetryAfter {
		return upErr.retryAfter, true
	}
	return 0, false
}

// upstreamRetryAfter reports the upstream Retry-After hint carried by err, or zero
// when the upstream did not supply one. A zero value means "no pacing instruction",
// so callers can treat it as "no opinion" without a separate presence flag.
func upstreamRetryAfter(err error) time.Duration {
	value, ok := retryAfterFromError(err)
	if !ok {
		return 0
	}
	return value
}

func recoveryWaitFromError(err error) time.Duration {
	if err == nil {
		return 0
	}
	if wait := upstreamRetryAfter(err); wait > 0 {
		return wait
	}
	var localErr *localRelayError
	if errors.As(err, &localErr) && localErr != nil {
		return localErr.retryAfter
	}
	return 0
}
