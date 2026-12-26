package relay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func readLineLimited(br *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		part, err := br.ReadSlice('\n')
		out = append(out, part...)
		if len(out) > limit {
			return nil, fmt.Errorf("sse line exceeds limit %d bytes", limit)
		}
		if err == nil {
			return out, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		// 允许返回已读部分 + err（调用方按 err 处理）
		return out, err
	}
}

type responsesIDScanner struct {
	buf bytes.Buffer
	id  string
	max int
}

func newResponsesIDScanner() *responsesIDScanner {
	return &responsesIDScanner{max: 256 * 1024}
}

func (s *responsesIDScanner) Feed(p []byte) {
	if s == nil || s.id != "" || len(p) == 0 {
		return
	}
	if s.buf.Len()+len(p) > s.max {
		return
	}
	_, _ = s.buf.Write(p)
	s.FeedJSONPayload(s.buf.Bytes())
}

func (s *responsesIDScanner) FeedJSONPayload(payload []byte) {
	if s == nil || s.id != "" || len(payload) == 0 || len(payload) > s.max {
		return
	}
	if id := responsesIDFromPayload(payload); id != "" {
		s.id = id
	}
}

func (s *responsesIDScanner) ID() string {
	if s == nil {
		return ""
	}
	return s.id
}

func responsesIDFromPayload(payload []byte) string {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || bytes.HasPrefix(payload, []byte("[DONE]")) {
		return ""
	}
	var envelope struct {
		ID       string `json:"id"`
		Response *struct {
			ID string `json:"id"`
		} `json:"response"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return ""
	}
	if id := strings.TrimSpace(envelope.ID); id != "" {
		return id
	}
	if envelope.Response != nil {
		return strings.TrimSpace(envelope.Response.ID)
	}
	return ""
}

// Only the public parts of an upstream error survive. Preserve event_id on
// realtime frames so clients can correlate the rejection to their input.
func safeClientFrameError(raw json.RawMessage, s clientErrorScope) map[string]string {
	var detail struct {
		Message string `json:"message"`
		Code    string `json:"code"`
		Type    string `json:"type"`
		EventID string `json:"event_id"`
	}
	if json.Unmarshal(raw, &detail) != nil {
		detail.Message = ""
	}
	msg, ok := sanitizeClientErrorText(detail.Message, s)
	if !ok {
		msg = "upstream stream failed"
	}
	typ := safeClientErrorType(detail.Type, 502)
	code := safeClientErrorCode(detail.Code, typ, s)
	out := map[string]string{"message": msg, "type": typ, "code": code}
	if detail.EventID != "" {
		out["event_id"] = detail.EventID
	}
	return out
}

// Rebuild the failure envelope, never the raw lines: even a malformed upstream
// terminal must end the stream once, without exposing its body or comment lines.
func sanitizeResponsesFailedFrameLines(payload []byte, s clientErrorScope) [][]byte {
	var frame struct {
		Response struct {
			ID    string          `json:"id"`
			Error json.RawMessage `json:"error"`
		} `json:"response"`
	}
	response := map[string]any{"object": "response", "status": "failed", "output": []any{}}
	if json.Unmarshal(payload, &frame) == nil && frame.Response.ID != "" {
		response["id"] = frame.Response.ID
	}
	if s.RequestModel != "" {
		response["model"] = s.RequestModel
	}
	response["error"] = safeClientFrameError(frame.Response.Error, s)
	out, _ := json.Marshal(map[string]any{"type": "response.failed", "response": response})
	return [][]byte{[]byte("event: response.failed\n"), append(append([]byte("data: "), out...), '\n'), []byte("\n")}
}

// responsesSSEFailedPayload：终态里的失败态（response.failed）。incomplete 不算失败——
// 它是有产出的截断收尾，口径与成功/失败记账分开。
func responsesSSEFailedPayload(event string, payload []byte) bool {
	if strings.TrimSpace(event) == "response.failed" {
		return true
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return false
	}
	return strings.TrimSpace(envelope.Type) == "response.failed"
}

func responsesSSETerminalPayload(event string, payload []byte) bool {
	if strings.HasPrefix(strings.TrimSpace(string(payload)), "[DONE]") {
		return true
	}
	event = strings.TrimSpace(event)
	switch event {
	case "response.completed", "response.failed", "response.incomplete":
		return true
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return false
	}
	switch strings.TrimSpace(envelope.Type) {
	case "response.completed", "response.failed", "response.incomplete":
		return true
	default:
		return false
	}
}
