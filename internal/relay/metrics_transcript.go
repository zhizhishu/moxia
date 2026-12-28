package relay

import "encoding/json"

// Freeze only the already-stored Messages DTO. Never capture raw passthrough
// fields, HTTP headers, query credentials or a new wire transcript.
// A configuration value matching user text must not suppress this snapshot.
func (m *RelayMetrics) freezeSubmittedMessages() {
	if m.InternalRequest == nil || len(m.InternalRequest.Messages) == 0 {
		return
	}
	b, err := json.Marshal(m.InternalRequest.Messages)
	if err != nil {
		return
	}
	// Keep the accepted transcript even when it exceeds one stored column. The
	// storage copy is bounded later by capLogColumn (after inline-binary stripping);
	// dropping the freeze here would let a long session or attachment fall back to
	// the rewritten outbound request instead of the administrator-visible original.
	// Do not keep an unbounded second copy for the entire upstream stream.
	// Very large inputs keep their accepted, binary-stripped prefix and a marker;
	// raw bytes must not be used to reconstruct an outbound transcript later.
	if len(b) > 2*logContentColumnLimit {
		clean := stripInlineBinaryForLog(string(b))
		if len(clean) > logContentColumnLimit {
			m.submittedTruncated = true
			m.submittedMessages = []byte(capLogColumn(clean))
			return
		}
		b = []byte(clean)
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
	if m.submittedTruncated {
		return string(m.submittedMessages)
	}
	fields["messages"] = m.submittedMessages
	merged, err := json.Marshal(fields)
	if err != nil {
		return requestContentForLogWith(m.InternalRequest, m.ParamOverride, c)
	}
	return stripInlineBinaryWith(string(merged), c)
}
