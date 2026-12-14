package relay

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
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
	ev := failureEvidenceFromError(err, 0, false, false)
	localStatus, localCode, _, isLocal := localRelayErrorDetails(err)
	if isLocal && localStatus >= 400 && localStatus < 600 && !ev.StreamError {
		if localCode == redactBodyTooLargeCode {
			return localStatus, "invalid_request_error", localCode, fmt.Sprintf(
				"request body exceeds the redaction scan limit (%d bytes); shorten the request — nothing was forwarded upstream",
				redactMaxScanBytes)
		}
		return localStatus, "", localCode, localErrorPublicMessage(unavailable)
	}
	if status, code, _, ok := clientAbortErrorDetails(err); ok {
		if code == "moxia_client_timeout" {
			return status, "", code, "request timed out before upstream response"
		}
		return status, "", code, "request canceled by client"
	}
	if status, typ, code, message, ok := terminalContentPolicyResponse(ev, s); ok {
		return status, typ, code, message
	}
	if status, code, _, ok := upstreamErrorDetails(err); ok && status >= 400 && status < 600 {
		if isContextWindowError(err) {
			return contextWindowProjection(ev, s)
		}
		if isRequestInvalidUpstreamError(err) || isClientRequestFault(ev) {
			return requestFaultProjection(ev, s)
		}
		if status >= 500 && !upstreamErrorStatusPassthrough() {
			status = http.StatusBadGateway
		}
		detail := ""
		if (status == 400 || status == 422) && !clientCredential.MatchString(ev.Message) {
			detail = ev.Message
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
		return localStatus, "", localCode, localErrorPublicMessage(unavailable)
	}
	if isRetryableUpstreamStreamError(err) {
		return http.StatusBadGateway, "", "moxia_upstream_empty_response", localErrorPublicMessage(
			"all upstream providers returned an empty response — the request may be too large for this model's providers, or they are overloaded; try a shorter request or a different model")
	}
	return http.StatusBadGateway, "", "moxia_all_channels_failed", localErrorPublicMessage(unavailable)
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
	case "redacted_upstream":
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
	_, _, _, msg := requestFaultProjection(failureEvidenceFromError(err, 0, false, false), clientErrorScope{})
	return msg
}
