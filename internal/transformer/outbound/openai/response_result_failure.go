package openai

import (
	"encoding/json"
	"strings"
)

// responsesStreamError is the error detail shape carried by a terminal Responses
// failure event. Code is kept as ResponsesErrorCode so both the OpenAI-style
// string codes and numeric status-like codes emitted by compatible gateways
// decode cleanly (see ResponsesErrorCode.UnmarshalJSON).
type responsesStreamError struct {
	Code    ResponsesErrorCode `json:"code,omitempty"`
	Type    string             `json:"type,omitempty"`
	Message string             `json:"message,omitempty"`
}

// ResponsesStreamFailure keeps the parsed upstream fields separate from the
// diagnostic Error text. Only the structured fields are policy replay evidence.
type ResponsesStreamFailure struct {
	Code, Type, Message string
}

func (e *ResponsesStreamFailure) Error() string {
	return "responses stream failed: " + e.reason()
}

func responsesStreamFailureReason(eventData []byte) string {
	return parseResponsesStreamFailure(eventData).reason()
}

func parseResponsesStreamFailure(eventData []byte) *ResponsesStreamFailure {
	var raw struct {
		Type     string                `json:"type"`
		Code     ResponsesErrorCode    `json:"code,omitempty"`
		Message  string                `json:"message,omitempty"`
		Error    *responsesStreamError `json:"error,omitempty"`
		Response *struct {
			Error *responsesStreamError `json:"error,omitempty"`
		} `json:"response,omitempty"`
	}
	if err := json.Unmarshal(eventData, &raw); err != nil {
		return &ResponsesStreamFailure{}
	}
	// Prefer the nested error carried on the response envelope for events that
	// normally wrap one (response.failed / response.completed); a bare "error"
	// event keeps the top-level `error` object. When the envelope has no error
	// but a top-level error object is present, fall back to that before using
	// the flattened top-level code/message.
	detail := raw.Error
	switch strings.TrimSpace(raw.Type) {
	case "response.failed", "response.completed":
		if raw.Response != nil && raw.Response.Error != nil {
			detail = raw.Response.Error
		} else if raw.Error != nil {
			detail = raw.Error
		}
	}
	// Flattened top-level code/message as the fallback when no nested error
	// object (or an empty one) is present.
	if detail == nil || (detail.Message == "" && detail.Code == "" && detail.Type == "") {
		detail = &responsesStreamError{Code: raw.Code, Message: raw.Message}
	}
	return &ResponsesStreamFailure{
		Code: strings.TrimSpace(string(detail.Code)), Type: strings.TrimSpace(detail.Type), Message: strings.TrimSpace(detail.Message),
	}
}

func (e *ResponsesStreamFailure) reason() string {
	// Preserve every piece of the upstream reason (message plus code/type when
	// present) so the failure is diagnosable. pack-1128 审查 P2：此处不打码——
	// 这段 reason 会烤进 error 本体经 attempts.Msg/relayLogs.Error 落库，本地/管理端
	// 按拍板必须原样；回下游客户端的打码由唯一出口 clientSafeUpstreamMessage 统一做。
	var parts []string
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	if e.Code != "" {
		parts = append(parts, "code: "+e.Code)
	}
	if e.Type != "" {
		parts = append(parts, "type: "+e.Type)
	}
	if len(parts) == 0 {
		return "upstream stream failed without error details"
	}
	return strings.Join(parts, ", ")
}
