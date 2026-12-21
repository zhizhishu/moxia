package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"reflect"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/redact"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	anthin "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	oaiin "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	anthout "github.com/zhizhishu/moxia/internal/transformer/outbound/authropic"
	oaiout "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

// Literal test words, registered only in the per-case in-memory session.
const lane4Word = "FixtureOrchid"
const lane4Escaped = "Fixture\"Orchid\\\r\n🌱End"

func lane4JSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func lane4Decode[T any](t *testing.T, b []byte) T {
	t.Helper()
	var value T
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("unexpected trailing JSON: %v", err)
	}
	return value
}

func TestPropertyLane4RedactRoundTrip(t *testing.T) {
	engine, err := redact.NewEngine()
	if err != nil {
		t.Fatal(err)
	}
	for seed := uint64(1); seed <= 8; seed++ {
		r := rand.New(rand.NewPCG(seed, 404))
		for i := 0; i < 128; i++ {
			t.Run(fmt.Sprintf("%d/%d", seed, i), func(t *testing.T) {
				proto := "anthropic_messages"
				if i%3 == 2 {
					proto = "openai_responses"
				}
				s, err := engine.NewSession("M", proto, false)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				if err := s.ApplyCustomRules([]string{lane4Word, lane4Escaped}, nil); err != nil {
					t.Fatal(err)
				}
				lane4ToolRoundTrip(t, s, r, i)
				lane4OpaqueWire(t, s, i%3, fmt.Sprintf("%d", r.Uint64()))
				if i == 2 {
					lane4SplitRestore(t, s, 1+r.IntN(30))
				}
			})
		}
	}
}

func lane4ToolRoundTrip(t *testing.T, s *redact.Session, r *rand.Rand, i int) {
	t.Helper()
	hit := i%7 != 0
	label := "plain 🐟 \" \r\n \\"
	if hit {
		label += " " + lane4Word + " " + lane4Escaped
	}
	large := json.Number(fmt.Sprint(int64(9007199254740993) + int64(r.IntN(65536))))
	var tree any = []any{large, nil, r.IntN(2) == 0, label, label}
	layers := 1 + r.IntN(3)
	for depth := 0; depth < layers; depth++ {
		if r.IntN(2) == 0 {
			tree = map[string]any{fmt.Sprintf("枝%d", depth): tree, "repeat": label}
		} else {
			tree = []any{label, tree}
		}
	}
	args := string(lane4JSON(t, tree))
	free, malformed := "free "+lane4Word+" \n🐟", "{incomplete "+lane4Word
	unsigned := "unsigned " + lane4Word
	source := []model.Message{{Role: "assistant", ReasoningContent: &unsigned, ToolCalls: []model.ToolCall{
		{Type: "function", Function: model.FunctionCall{Arguments: args}},
		{Type: model.ToolCallTypeCustom, Function: model.FunctionCall{Arguments: free}},
		{Type: "function", Function: model.FunctionCall{Arguments: malformed}},
	}}}
	before := lane4JSON(t, source)
	masked, err := redactMessagesUnsignedReasoning(s, source)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, lane4JSON(t, source)) || *source[0].ReasoningContent != unsigned {
		t.Fatal("source mutated")
	}
	if masked[0].ReasoningContent == nil || *masked[0].ReasoningContent == unsigned ||
		!redactTokenRe.MatchString(*masked[0].ReasoningContent) {
		t.Fatal("unsigned reasoning control was not masked")
	}
	encoded := masked[0].ToolCalls[0].Function.Arguments
	if hit {
		if !redactTokenRe.MatchString(encoded) || strings.Contains(encoded, lane4Word) || strings.Contains(encoded, "Fixture") {
			t.Fatal("matched tool arguments were not fully masked")
		}
	} else if encoded != args {
		t.Fatal("unmatched tool arguments changed")
	}
	for _, call := range masked[0].ToolCalls[1:] {
		if strings.Contains(call.Function.Arguments, lane4Word) || !redactTokenRe.MatchString(call.Function.Arguments) {
			t.Fatal("freeform or non-JSON control was not masked")
		}
	}
	ra := relayAttempt{redactSession: s, redactApplied: true}
	resp := &model.InternalLLMResponse{Choices: []model.Choice{{Message: &masked[0]}}}
	beforeRestore := lane4JSON(t, resp)
	got := ra.restoreInternalResponseTexts(resp)
	if !bytes.Equal(beforeRestore, lane4JSON(t, resp)) {
		t.Fatal("restore mutated its input")
	}
	// Decode the outer tool record AND its embedded JSON string, without float64.
	type toolRecord struct{ Function struct{ Arguments string } }
	calls := lane4Decode[[]toolRecord](t, lane4JSON(t, got.Choices[0].Message.ToolCalls))
	if len(calls) != 3 || !reflect.DeepEqual(lane4Decode[any](t, []byte(calls[0].Function.Arguments)), lane4Decode[any](t, []byte(args))) {
		t.Fatal("tool JSON tree, array order, or number changed")
	}
	if calls[1].Function.Arguments != free || calls[2].Function.Arguments != malformed {
		t.Fatal("freeform or non-JSON string failed to round trip")
	}
}

// Construct requests using both actual same-protocol adapters. Only read the
// generated request body; no client, server, transport, account or DB is used.
func lane4OpaqueWire(t *testing.T, s *redact.Session, kind int, suffix string) {
	t.Helper()
	opaque := "opaque/" + suffix + "/" + lane4Word
	signedText := "thinking " + lane4Word + " 🌱"
	arg := map[string]string{"leaf": lane4Word}
	var state, tool map[string]any
	var src []byte
	api := inbound.InboundTypeAnthropic
	if kind == 2 {
		api = inbound.InboundTypeOpenAIResponse
		state = map[string]any{"type": "reasoning", "encrypted_content": opaque,
			"summary": []any{map[string]string{"type": "summary_text", "text": signedText}}}
		tool = map[string]any{"type": "function_call", "call_id": "call_fixture", "name": "sample", "arguments": string(lane4JSON(t, arg))}
		src = lane4JSON(t, map[string]any{"model": "fixture-model", "input": []any{state, tool}})
	} else {
		if kind == 0 {
			state = map[string]any{"type": "thinking", "signature": opaque, "thinking": signedText}
		} else {
			state = map[string]any{"type": "redacted_thinking", "data": opaque}
		}
		tool = map[string]any{"type": "tool_use", "id": "toolu_fixture", "name": "sample", "input": arg}
		src = lane4JSON(t, map[string]any{"model": "fixture-model", "max_tokens": 32,
			"messages": []any{map[string]any{"role": "assistant", "content": []any{state, tool}}}})
	}

	wire := func(mask bool) []json.RawMessage {
		var req *model.InternalLLMRequest
		var err error
		if kind == 2 {
			req, err = (&oaiin.ResponseInbound{}).TransformRequest(t.Context(), src)
		} else {
			req, err = (&anthin.MessagesInbound{}).TransformRequest(t.Context(), src)
		}
		if err != nil {
			t.Fatal(err)
		}
		if mask {
			// An already-protected attempt, with its session and synthetic words
			// installed. No settings lookup or account-dependent setup is needed.
			req.RawRequest = bytes.Clone(src)
			originalMessages, originalInput := req.Messages, req.ResponsesInputRaw
			messagesSnapshot, inputSnapshot := lane4JSON(t, originalMessages), bytes.Clone(originalInput)
			ra := relayAttempt{relayRequest: &relayRequest{inboundType: api, internalRequest: req, redactRequired: true},
				channel: &dbmodel.Channel{RedactEnabled: true}, redactSession: s}
			if err := ra.applyInboundRedactionCore(); err != nil {
				t.Fatal(err)
			}
			if !ra.redactApplied || !bytes.Equal(req.RawRequest, src) ||
				!bytes.Equal(inputSnapshot, originalInput) || !bytes.Equal(messagesSnapshot, lane4JSON(t, originalMessages)) {
				t.Fatal("redaction skipped or mutated original data")
			}
		}
		var httpReq *http.Request
		if kind == 2 {
			httpReq, err = (&oaiout.ResponseOutbound{}).TransformRequest(t.Context(), req, "https://upstream.example", "")
		} else {
			httpReq, err = (&anthout.MessageOutbound{}).TransformRequest(t.Context(), req, "https://upstream.example", "")
		}
		if err != nil {
			t.Fatal(err)
		}
		defer httpReq.Body.Close()
		raw, err := io.ReadAll(httpReq.Body)
		if err != nil {
			t.Fatal(err)
		}
		envelope := lane4Decode[struct {
			Input    []json.RawMessage
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}](t, raw)
		if kind == 2 {
			return envelope.Input
		}
		var blocks []json.RawMessage
		for _, msg := range envelope.Messages {
			if msg.Role == "assistant" {
				blocks = append(blocks, lane4Decode[[]json.RawMessage](t, msg.Content)...)
			}
		}
		return blocks
	}
	off, on := wire(false), wire(true)
	if len(off) != 2 || len(on) != 2 || !bytes.Equal(off[0], on[0]) {
		t.Fatal("protected block changed bytes, order or count")
	}
	actualState := lane4Decode[map[string]json.RawMessage](t, on[0])
	for k, v := range state {
		if !reflect.DeepEqual(lane4Decode[any](t, actualState[k]), lane4Decode[any](t, lane4JSON(t, v))) {
			t.Fatalf("protected block field %s differs from fixture", k)
		}
	}
	leaf := func(block json.RawMessage) string {
		b := lane4Decode[map[string]json.RawMessage](t, block)
		if lane4Decode[string](t, b["type"]) != tool["type"] {
			t.Fatal("wrong adjacent tool block")
		}
		payload := b["input"]
		if kind == 2 {
			payload = []byte(lane4Decode[string](t, b["arguments"]))
		}
		return lane4Decode[map[string]string](t, payload)["leaf"]
	}
	original, masked := leaf(off[1]), leaf(on[1])
	restored, err := s.RestoreText(masked)
	if err != nil || original != lane4Word || !redactTokenRe.MatchString(masked) || restored != original {
		t.Fatal("adjacent tool field must be masked and reversible")
	}
}

func lane4SplitRestore(t *testing.T, s *redact.Session, split int) {
	t.Helper()
	token, err := s.RedactText(lane4Word)
	if err != nil || !redactTokenRe.MatchString(token) {
		t.Fatal("expected registered fixture token")
	}
	ra := relayAttempt{redactSession: s, redactApplied: true}
	var out bytes.Buffer
	emit := func(event map[string]any) {
		wire := append([]byte("data: "), lane4JSON(t, event)...)
		b, err := ra.restoreClientStreamSse(append(wire, '\n', '\n'))
		if err != nil {
			t.Fatal(err)
		}
		out.Write(b)
	}
	for _, part := range []string{token[:split], token[split:]} {
		emit(map[string]any{"type": "response.output_text.delta", "item_id": "msg_fixture", "output_index": 0, "content_index": 0, "delta": part})
	}
	item := map[string]any{"type": "message", "id": "msg_fixture", "content": []any{map[string]string{"type": "output_text", "text": token}}}
	emit(map[string]any{"type": "response.completed", "response": map[string]any{"output": []any{item}}})
	tail, err := ra.redactFlushClientSse()
	if err != nil {
		t.Fatal(err)
	}
	out.Write(tail)
	var deltas strings.Builder
	terminals := 0
	for _, block := range splitClientSseEvents(out.String()) {
		_, data := parseClientSseEvent(block)
		var event struct {
			Type, Delta string
			Response    struct {
				Output []struct {
					ID      string
					Content []struct{ Text string }
				}
			}
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatal(err)
		}
		switch event.Type {
		case "response.output_text.delta":
			deltas.WriteString(event.Delta)
		case "response.completed":
			terminals++
			items := event.Response.Output
			if len(items) != 1 || items[0].ID != "msg_fixture" || len(items[0].Content) != 1 || items[0].Content[0].Text != lane4Word {
				t.Fatal("terminal text not restored for matching slot")
			}
		}
	}
	if deltas.String() != lane4Word || terminals != 1 {
		t.Fatal("split delta or terminal not restored")
	}
}
