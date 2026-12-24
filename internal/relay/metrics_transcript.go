package relay

import (
	"encoding/json"

	"github.com/zhizhishu/moxia/internal/snapshot"
)

// Freeze only the already-stored Messages DTO. Never capture raw passthrough
// fields, HTTP headers, query credentials or a new wire transcript.
// Do not add another retained copy of configured operator material.
func (m *RelayMetrics) freezeSubmittedMessages() {
	if m.InternalRequest == nil || len(m.InternalRequest.Messages) == 0 {
		return
	}
	b, err := json.Marshal(m.InternalRequest.Messages)
	if err != nil || len(b) > logContentColumnLimit {
		return
	}
	original := string(b)
	if snapshot.OperatorLogText(original) != original {
		return
	}
	m.submittedMessages = b
}

// Only the client transcript wins over an outbound messages override. Other
// existing overrides and storage/binary budgets keep their original semantics.
func (m *RelayMetrics) requestTranscriptForLog(c *imageCapture) string {
	if len(m.submittedMessages) == 0 {
		return requestContentForLogWith(m.InternalRequest, m.ParamOverride, c)
	}
	// Raw JSON values keep tool argument numbers exact; do not round-trip
	// the transcript through map[string]any (float64).
	base := *m.InternalRequest
	base.Messages = nil
	b, err := json.Marshal(&base)
	if err != nil {
		return requestContentForLogWith(m.InternalRequest, m.ParamOverride, c)
	}
	var fields, override map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil || fields == nil {
		return requestContentForLogWith(m.InternalRequest, m.ParamOverride, c)
	}
	if m.ParamOverride != "" && json.Unmarshal([]byte(m.ParamOverride), &override) == nil {
		for k, v := range override {
			fields[k] = v
		}
	}
	fields["messages"] = m.submittedMessages
	merged, err := json.Marshal(fields)
	if err != nil {
		return requestContentForLogWith(m.InternalRequest, m.ParamOverride, c)
	}
	return stripInlineBinaryWith(string(merged), c)
}
