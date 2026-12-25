package relay

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	transformmodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// Project a separate wire representation. No part of the error or its audit
// evidence is mutated or substituted before the routing decision is made.
func relayErrorResponseFor(err error, s clientErrorScope) (status int, typ, code, msg string) {
	status, typ, code, msg = classifyClientError(err, s)
	typ = safeClientErrorType(typ, status)
	code = safeClientErrorCode(code, typ, s)
	return status, typ, code, clientSafeUpstreamMessage(msg, s.Secrets...)
}

func classifyClientError(err error, s clientErrorScope) (int, string, string, string) {
	const unavailable = "service temporarily unavailable, please retry"
	var clientReqErr *transformmodel.ClientRequestError
	if errors.As(err, &clientReqErr) && clientReqErr != nil {
		status := clientReqErr.StatusCode
		if status < 400 || status >= 600 {
			status = http.StatusBadRequest
		}
		typ := clientReqErr.Type
		if typ == "" {
			typ = "invalid_request_error"
		}
		code := clientReqErr.Code
		if code == "" {
			code = typ
		}
		msg := clientReqErr.Message
		if msg == "" {
			msg = "invalid request"
		}
		return status, typ, code, msg
	}
	ev := failureEvidenceFromError(err, 0, false, false)
	localStatus, localCode, _, isLocal := localRelayErrorDetails(err)
	if isLocal && localStatus == http.StatusServiceUnavailable &&
		(localCode == "moxia_rescue_revoked" || localCode == "moxia_rescue_outside_plan") {
		// These are private authorization decisions, never upstream diagnostics.
		return publicFailureProjection(s.RequestID)
	}
	if isLocal && localStatus >= 400 && localStatus < 600 && !ev.StreamError {
		if localCode == redactBodyTooLargeCode {
			return localStatus, "invalid_request_error", localCode, fmt.Sprintf(
				"request body exceeds the redaction scan limit (%d bytes); shorten the request — nothing was forwarded upstream",
				redactMaxScanBytes)
		}
		// 统一档位：本地 5xx（无可用渠道 / 救援窗口耗尽 / 熔断全开）也是上游类失败，
		// 与上游自己的 5xx 同一投影；本地 4xx（闸门限流、请求过大、客户端取消）是
		// 我们自己的限额/客户端问题，照实返回。
		if unifiedPublicErrors() && localStatus >= 500 {
			return publicFailureProjection(s.RequestID)
		}
		return localStatus, "", localCode, localErrorPublicMessage(unavailable)
	}
	if status, code, _, ok := clientAbortErrorDetails(err); ok {
		if code == "moxia_client_timeout" {
			return status, "", code, "request timed out before upstream response"
		}
		return status, "", code, "request canceled by client"
	}
	// ev.Message is already an admin-redacted summary. Check the original
	// message (the original body for an unparsed summary) before publishing
	// any part of that summary. Keep the referee's evidence unchanged.
	up := upstreamErrorOf(err)
	publicEv := ev
	var parsed, publicMessage string
	if up != nil && (up.statusCode == http.StatusBadRequest || up.statusCode == http.StatusUnprocessableEntity) {
		parsed = extractUpstreamErrorMessage([]byte(up.Body()))
		raw := strings.TrimSpace(firstNonEmpty(parsed, up.Body()))
		// The credential-only redactor also recognizes shapes such as cloud
		// access keys, JWTs and long hex tokens. Compare before general
		// public-text sanitization, which also rewrites non-secret details.
		if clientCredential.MatchString(raw) || clientSafeUpstreamText(raw) != raw {
			publicEv.Message = ""
		} else if s.RequestModel != "" || !clientVendor.MatchString(parsed) {
			publicMessage = parsed
		}
	}
	if status, typ, code, message, ok := terminalContentPolicyResponse(publicEv, s); ok {
		return status, typ, code, message
	}
	if status, code, _, ok := upstreamErrorDetails(err); ok && status >= 400 && status < 600 {
		if isContextWindowError(err) {
			return contextWindowProjection(publicEv, s)
		}
		if unifiedPublicErrors() {
			if status == http.StatusRequestEntityTooLarge && (strings.EqualFold(ev.Code, "context_length_exceeded") || strings.EqualFold(ev.Type, "context_length_exceeded")) {
				// A parsed context overflow belongs to the caller. An opaque
				// upstream payload/transport limit, even with similar prose, does not.
				_, typ, code, msg := contextWindowProjection(ev, s)
				return status, typ, code, msg
			}
			// A non-policy 403/404 is a supplier failure even if its prose or
			// generic error type looks like a bad request.
			if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
				return publicFailureProjection(s.RequestID)
			}
			if isModelNotFoundUpstreamError(up) || publicHTTPCapacityFailure(ev, parsed) {
				return publicFailureProjection(s.RequestID)
			}
			// An ordinary 400/422 need not repeat its status in a code or
			// message. Don't expose the raw diagnostic used by the referee
			// when no public message field could be parsed.
			publicEv.Message = publicMessage
			return requestFaultProjection(publicEv, s)
		}
		if isRequestInvalidUpstreamError(err) || isClientRequestFault(ev) {
			return requestFaultProjection(publicEv, s)
		}
		if status >= 500 && !upstreamErrorStatusPassthrough() {
			status = http.StatusBadGateway
		}
		detail := ""
		if status == 400 || status == 422 {
			detail = publicEv.Message
		}
		return status, ev.Type, upstreamErrorPublicCode(code), projectClientErrorMessage(detail, "upstream request failed", s)
	}
	if (ev.StreamError || ev.StatusCode == 0) && isClientRequestFault(ev) {
		if strings.EqualFold(ev.Code, "context_length_exceeded") || matchContextWindowText(strings.ToLower(ev.Message)) {
			return contextWindowProjection(ev, s)
		}
		return requestFaultProjection(ev, s)
	}
	if isLocal && localStatus >= 400 && localStatus < 600 {
		if unifiedPublicErrors() && localStatus >= 500 {
			return publicFailureProjection(s.RequestID)
		}
		return localStatus, "", localCode, localErrorPublicMessage(unavailable)
	}
	if unifiedPublicErrors() {
		// 上游 0 状态（断连/首字超时/零内容 EOF）与「全部候选失败」「救援窗口耗尽」：
		// 同样是上游类失败，统一 503。
		return publicFailureProjection(s.RequestID)
	}
	if isRetryableUpstreamStreamError(err) {
		return http.StatusBadGateway, "", "moxia_upstream_empty_response", localErrorPublicMessage(
			"all upstream providers returned an empty response — the request may be too large for this model's providers, or they are overloaded; try a shorter request or a different model")
	}
	return http.StatusBadGateway, "", "moxia_all_channels_failed", localErrorPublicMessage(unavailable)
}

// publicHTTPCapacityFailure classifies only the wire response of a 400/422.
// A generic invalid_request_error wrapper is neither evidence of a bad
// parameter nor a reason to discard a specific supplier capacity error.
func publicHTTPCapacityFailure(ev errorjudge.Evidence, message string) bool {
	detail := strings.ToLower(strings.Join([]string{ev.Code, ev.Type, message}, " "))
	detail = strings.ReplaceAll(detail, "invalid_request_error", "")
	if matchRequestInvalidText(detail) || matchContextWindowText(detail) {
		return false
	}
	for _, marker := range errorjudge.RequestFaultCodes {
		if marker != "invalid_request_error" && strings.Contains(detail, marker) {
			return false
		}
	}
	for _, marker := range []string{"invalid_parameter", "invalid parameter", "missing required", "unsupported parameter", "unknown parameter", "unknown field", "invalid value", "must be a positive", "must be an integer"} {
		if strings.Contains(detail, marker) {
			return false
		}
	}
	for _, field := range []string{ev.Code, ev.Type} {
		switch strings.ToLower(strings.TrimSpace(field)) {
		case "overloaded", "overloaded_error", "server_overloaded", "rate_limit_error", "rate_limit_exceeded", "resource_exhausted", "insufficient_capacity":
			return true
		}
	}
	// The routing-only TransientCapacity flag scans the whole body for bare
	// "capacity", but a generic error type can also suppress it. Neither
	// should affect the public response. Classify specific evidence instead.
	if message == "" {
		// An unstructured body can supply an exact load signal; don't search
		// private diagnostics or unparsed JSON for an incidental substring.
		switch strings.ToLower(strings.TrimSpace(ev.Message)) {
		case "busy", "overloaded", "server is overloaded", "temporarily overloaded", "temporarily unavailable", "too many requests", "rate limit exceeded", "at capacity":
			return true
		}
		return false
	}
	lower := strings.ToLower(message)
	switch strings.TrimSpace(lower) {
	case "busy", "overloaded":
		return true
	}
	for _, marker := range []string{"server overloaded", "server is overloaded", "server is busy", "temporarily overloaded", "temporarily unavailable", "rate limit exceeded", "too many requests", "at capacity"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isClientRequestFault(ev errorjudge.Evidence) bool {
	if ev.StatusCode == 401 || ev.StatusCode == 429 || ev.StatusCode >= 500 {
		return false
	}
	text := strings.ToLower(strings.Join([]string{ev.Type, ev.Code, ev.Message, ev.ErrorText}, " "))
	for _, code := range errorjudge.RequestFaultCodes {
		if strings.Contains(text, code) {
			return true
		}
	}
	return false
}

func requestFaultProjection(ev errorjudge.Evidence, s clientErrorScope) (int, string, string, string) {
	status := ev.StatusCode
	if status < 400 || status >= 500 {
		status = http.StatusBadRequest
	}
	code := firstNonEmpty(ev.Code, ev.Type, "invalid_request_error")
	return status, ev.Type, code, projectClientErrorMessage(ev.Message, "upstream rejected this request as invalid", s)
}

func contextWindowProjection(ev errorjudge.Evidence, s clientErrorScope) (int, string, string, string) {
	const hint = "prompt is too long: the request exceeds this model's context window; reduce the input and retry"
	if !upstreamErrorStatusPassthrough() {
		ev.Message = ""
	}
	return http.StatusBadRequest, "invalid_request_error", "context_length_exceeded", projectClientErrorMessage(ev.Message, hint, s)
}

func terminalContentPolicyResponse(ev errorjudge.Evidence, s clientErrorScope) (status int, typ, code, message string, ok bool) {
	if ev.LocalRoute || ev.CircuitOpen || ev.NoCandidates || ev.StatusCode == 401 || ev.StatusCode == 429 || ev.StatusCode >= 500 {
		return 0, "", "", "", false
	}
	code, ok = errorjudge.StructuredPolicyDenial(ev)
	if !ok {
		return 0, "", "", "", false
	}
	status = ev.StatusCode
	if status < 400 {
		status = http.StatusBadRequest
	}
	return status, ev.Type, code, projectClientErrorMessage(ev.Message, "request rejected by content policy", s), true
}

func projectClientErrorMessage(raw, fallback string, s clientErrorScope) string {
	switch upstreamErrorBodyMode() {
	case "custom_message":
		return firstNonEmpty(upstreamErrorCustomMessage(), fallback)
	case dbmodel.UpstreamErrorBodyModeUnified, "redacted_upstream":
		// 统一档位下这里只剩「客户端自己的错误」（上游类失败已在上面被统一投影吃掉），
		// 所以与 redacted_upstream 同口径：解析得出、可安全遮蔽的原文就照实给，
		// 让调用方知道到底哪个参数不对——这不是上游身份信息。
		// An unparsed error envelope may include arbitrary private diagnostics.
		if raw = strings.TrimSpace(raw); raw != "" && !strings.HasPrefix(raw, "{") && !strings.HasPrefix(raw, "[{") {
			if msg, ok := sanitizeClientErrorText(raw, s); ok {
				return msg
			}
		}
	}
	return fallback
}

func requestInvalidUserMessage(err error) string {
	_, _, _, msg := relayErrorResponseFor(err, clientErrorScope{})
	return msg
}
