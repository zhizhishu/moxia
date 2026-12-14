package relay

import (
	"bytes"
	"encoding/json"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound/gemini"
)

func isGeminiOutbound(outAdapter model.Outbound) bool {
	_, ok := outAdapter.(*gemini.MessagesOutbound)
	return ok
}

// Gemini can return an error in a successful HTTP stream, either as an
// object or in a batch. Never inspect nested tool data or generated text.
func sniffGeminiStreamError(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	frames := []json.RawMessage{trimmed}
	if trimmed[0] == '[' {
		frames = nil
		if json.Unmarshal(trimmed, &frames) != nil {
			return nil
		}
	}
	for _, frame := range frames {
		var envelope struct {
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(frame, &envelope) != nil {
			continue
		}
		raw := envelope.Error
		if len(raw) < 3 || raw[0] != '{' || len(bytes.TrimSpace(raw[1:len(raw)-1])) == 0 {
			continue
		}
		diagnostic, _ := imagesSSEErrorPayload("", frame)
		return &upstreamStreamFrameError{payload: string(trimmed), diagnostic: diagnostic}
	}
	return nil
}
