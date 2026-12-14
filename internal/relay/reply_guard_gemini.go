package relay

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

func newReplyGuardItemID() string {
	var id [12]byte
	rand.Read(id[:])
	return "msg_" + hex.EncodeToString(id[:])
}

type replyGuardGeminiEnvelope struct {
	ResponseID   string          `json:"responseId,omitempty"`
	ModelVersion string          `json:"modelVersion,omitempty"`
	Usage        json.RawMessage `json:"usageMetadata,omitempty"`
}

type replyGuardGeminiChunk struct {
	replyGuardGeminiEnvelope
	Candidates []struct {
		Index   int `json:"index"`
		Content struct {
			Parts []struct {
				Text    string `json:"text"`
				Thought bool   `json:"thought"`
			} `json:"parts"`
		} `json:"content"`
		Finish string `json:"finishReason"`
	} `json:"candidates"`
}

func (e replyGuardGeminiEnvelope) stopped(index int, thought, message string) []byte {
	var parts []any
	if thought != "" {
		parts = append(parts, map[string]any{"thought": true, "text": thought})
	}
	parts = append(parts, map[string]any{"text": message})
	return encodeReplyGuardJSON(struct {
		replyGuardGeminiEnvelope
		Candidates []any `json:"candidates"`
	}{e, []any{map[string]any{
		"index": index, "finishReason": "SAFETY",
		"content": map[string]any{"role": "model", "parts": parts},
	}}})
}

func matchReplyGuardGeminiWhole(body []byte, guard *requestaudit.CompiledReplyGuard, model string) ([]byte, *replyGuardHit) {
	var doc replyGuardGeminiChunk
	if json.Unmarshal(body, &doc) != nil {
		return nil, nil
	}
	for _, candidate := range doc.Candidates {
		var content, reasoning strings.Builder
		for _, part := range candidate.Content.Parts {
			if !part.Thought {
				content.WriteString(part.Text)
			} else if guard.ChecksReasoning() {
				reasoning.WriteString(part.Text)
			}
		}
		hit := matchReplyGuardTexts(guard, model, []string{content.String()}, replyGuardContent)
		if hit == nil && reasoning.Len() > 0 {
			hit = matchReplyGuardTexts(guard, model, []string{reasoning.String()}, replyGuardReasoning)
		}
		if hit != nil {
			return doc.stopped(candidate.Index, "", guard.Message()), hit
		}
	}
	return nil, nil
}

// Gemini 一帧可以携带多个候选。按候选单独匹配，按原帧整体放行，不拆工具或签名。
type replyGuardGeminiState struct {
	replyGuardGeminiEnvelope
	index   int
	tracks  map[int]*geminiGuardTrack
	pending []geminiGuardFrame
}

type geminiGuardTrack struct {
	kind  replyGuardTextKind
	held  string
	runes int
	done  bool
}

type geminiGuardSpan struct {
	track *geminiGuardTrack
	end   int
	size  int
}

type geminiGuardFrame struct {
	raw   []byte
	spans []geminiGuardSpan
}

func (w *replyGuardWriter) dispatchDefaultEventLocked(frame replyGuardSSEFrame, raw []byte) error {
	if w.protocol != inbound.InboundTypeGemini {
		return w.handleChatEventLocked(frame, raw)
	}
	var chunk replyGuardGeminiChunk
	if json.Unmarshal([]byte(frame.data), &chunk) != nil {
		return w.passEventLocked(raw)
	}
	if w.gemini == nil {
		w.gemini = &replyGuardGeminiState{tracks: make(map[int]*geminiGuardTrack)}
	}
	g := w.gemini
	if chunk.ResponseID != "" {
		g.ResponseID = chunk.ResponseID
	}
	if chunk.ModelVersion != "" {
		g.ModelVersion = chunk.ModelVersion
	}
	if len(chunk.Usage) > 0 {
		g.Usage = chunk.Usage
	}
	var event geminiGuardFrame
	for _, candidate := range chunk.Candidates {
		index := candidate.Index
		track := g.tracks[index]
		for _, part := range candidate.Content.Parts {
			if part.Text == "" || (part.Thought && !w.guard.ChecksReasoning()) {
				continue
			}
			kind := replyGuardContent
			if part.Thought {
				kind = replyGuardReasoning
			}
			if track == nil || track.kind != kind {
				if track != nil {
					track.done = true
				}
				track = &geminiGuardTrack{kind: kind}
				g.tracks[index] = track
			}
			g.index = index
			track.held += part.Text
			if w.scanSegmentLocked(track.held, kind) {
				return nil
			}
			track.runes += utf8.RuneCountInString(part.Text)
			event.spans = append(event.spans, geminiGuardSpan{track, track.runes, len(part.Text)})
		}
		if candidate.Finish != "" && track != nil {
			track.done = true
			delete(g.tracks, index)
		}
	}
	if len(event.spans) == 0 && len(g.pending) == 0 {
		return w.outLocked(raw)
	}
	event.raw = bytes.Clone(raw)
	g.pending = append(g.pending, event)
	return w.releaseGeminiLocked(false)
}

func (w *replyGuardWriter) releaseGeminiLocked(all bool) error {
	g := w.gemini
	for len(g.pending) != 0 {
		event := g.pending[0]
		for _, span := range event.spans {
			if !all && !span.track.done && span.track.runes-span.end < w.guard.HoldRunes() {
				return nil
			}
		}
		for _, span := range event.spans {
			span.track.held = span.track.held[span.size:]
			if span.track.kind == replyGuardContent {
				w.contentEmitted = true
			}
		}
		g.pending = g.pending[1:]
		if err := w.outLocked(event.raw); err != nil {
			return err
		}
	}
	return nil
}

func (w *replyGuardWriter) dispatchDefaultStopLocked(safe string, kind replyGuardTextKind, sep, message string) {
	if w.protocol != inbound.InboundTypeGemini {
		w.stopChatLocked(safe, kind, sep, message)
		return
	}
	// 不能把未放行的思考片段当作普通可见文本返回。
	var thought string
	if kind == replyGuardReasoning {
		thought, safe = safe, ""
	}
	terminal := w.gemini.stopped(w.gemini.index, thought, safe+sep+message)
	w.emitFrameLocked([]byte("data: " + string(terminal) + "\n\n"))
	w.gemini = nil
}
