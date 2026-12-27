package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// opaqueOpenAICiphertexts are values this inbound cannot identify beyond "not ours":
// the invariant is that every one of them is source-tagged as OpenAI, so none can be
// replayed to a Claude or Gemini upstream as that provider's signature.
func opaqueOpenAICiphertexts() []string {
	return []string{
		"gAAAAABencrypted-nonstream",
		"gAAAAABp3Xk2Q9sR4mQwYk8m3S0h0uH8Q3s1c9g7nQ8m2k5V6x0bR1tZ4wJ7yA",
		"opaque-gateway-blob-1",
		strings.Repeat("zZ1+", 40),
		"blob.with.dot",
	}
}

// C-P0-5: an arbitrary opaque ciphertext (no marker, no provider tag) is an OpenAI
// blob. Leaving it bare is what let a raw OpenAI ciphertext reach a Claude upstream as
// thinking.signature.
func TestEncryptedContentReasoningSignatureTagsArbitraryCiphertext(t *testing.T) {
	for index, ciphertext := range opaqueOpenAICiphertexts() {
		t.Run("ciphertext-"+string(rune('a'+index)), func(t *testing.T) {
			value := ciphertext
			got := encryptedContentReasoningSignature(&value)
			raw, ok := model.OpenAIEncryptedContent(&got)
			if !ok {
				t.Fatalf("ciphertext %q was not source-tagged, got %q", ciphertext, got)
			}
			if raw != ciphertext {
				t.Fatalf("tagged value decodes to %q, want the original bytes %q", raw, ciphertext)
			}
			if strings.Count(got, "\x00rs-openai-enc:") != 1 {
				t.Fatalf("expected exactly one OpenAI tag, got %q", got)
			}
			if again := encryptedContentReasoningSignature(&got); again != got {
				t.Fatalf("tagging is not idempotent: %q -> %q", got, again)
			}
		})
	}
}

// C-P0-5: every provider tag that already exists on the way in is preserved
// byte-for-byte (no repeated tagging, no relabelling).
func TestEncryptedContentReasoningSignaturePreservesProviderTags(t *testing.T) {
	testCases := []struct {
		name  string
		value string
	}{
		{name: "gemini thought signature", value: model.TagGeminiThoughtSignature("gemini-thought-signature")},
		{name: "anthropic redacted thinking", value: model.EncodeRedactedThinkingSignature("redacted-opaque-data")},
		{name: "openai encrypted content", value: model.TagOpenAIEncryptedContent("gAAAAABopaque-from-a-gateway")},
		{name: "gemini tag over empty payload", value: model.TagGeminiThoughtSignature("")},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			value := testCase.value
			if got := encryptedContentReasoningSignature(&value); got != value {
				t.Fatalf("existing tag rewritten: got %q, want %q", got, value)
			}
			first := encryptedContentReasoningSignature(&value)
			if second := encryptedContentReasoningSignature(&first); second != first {
				t.Fatalf("tagging is not idempotent: first %q, second %q", first, second)
			}
		})
	}
}

// C-P0-5: the explicit Claude echo marker decodes back to the bare signature the
// Anthropic outbound replays. Detection is exact-prefix only.
func TestClaudeEchoReasoningSignatureDecode(t *testing.T) {
	testCases := []struct {
		name   string
		value  string
		want   string
		wantOK bool
	}{
		{name: "marked signature", value: reasoningSigClaudeEchoPrefix + "claude-sig", want: "claude-sig", wantOK: true},
		{name: "empty payload", value: reasoningSigClaudeEchoPrefix, want: "", wantOK: true},
		{name: "bare signature", value: "claude-sig", want: "", wantOK: false},
		{name: "openai tag", value: model.TagOpenAIEncryptedContent("blob"), want: "", wantOK: false},
		{name: "leading whitespace", value: " " + reasoningSigClaudeEchoPrefix + "claude-sig", want: "", wantOK: false},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			got, ok := claudeEchoReasoningSignature(testCase.value)
			if ok != testCase.wantOK || got != testCase.want {
				t.Fatalf("decode(%q) = (%q, %v), want (%q, %v)", testCase.value, got, ok, testCase.want, testCase.wantOK)
			}
		})
	}
}

func TestEncryptedContentReasoningSignatureStripsClaudeEcho(t *testing.T) {
	marked := reasoningSigClaudeEchoPrefix + "claude-thinking-signature"
	bare := encryptedContentReasoningSignature(&marked)
	if bare != "claude-thinking-signature" {
		t.Fatalf("marked echo = %q, want the bare signature", bare)
	}
	if model.HasProviderReasoningTag(&bare) || strings.HasPrefix(bare, reasoningSigClaudeEchoPrefix) {
		t.Fatalf("stripped echo must stay a bare signature, got %q", bare)
	}
}

// A crafted marker wrapping a foreign tag must not be stripped into a bare value:
// the payload would otherwise be replayed as the wrong provider's signature.
func TestEncryptedContentReasoningSignatureRejectsForeignPayloadUnderEchoMarker(t *testing.T) {
	foreign := model.TagGeminiThoughtSignature("foreign-gemini-blob")
	testCases := []string{
		reasoningSigClaudeEchoPrefix + foreign,
		reasoningSigClaudeEchoPrefix + reasoningSigClaudeEchoPrefix + "double",
		reasoningSigClaudeEchoPrefix,
	}

	for index, value := range testCases {
		got := encryptedContentReasoningSignature(&value)
		if got == foreign || got == "double" || got == "" {
			t.Fatalf("case %d: crafted marker payload %q must not decode to a bare signature, got %q", index, value, got)
		}
		raw, ok := model.OpenAIEncryptedContent(&got)
		if !ok || raw != value {
			t.Fatalf("case %d: crafted marker payload %q must be treated as an opaque OpenAI blob, got %q", index, value, got)
		}
	}
}

func TestEncryptedContentReasoningSignatureEmptyInput(t *testing.T) {
	if got := encryptedContentReasoningSignature(nil); got != "" {
		t.Fatalf("nil encrypted_content = %q, want absent", got)
	}
	for _, blank := range []string{"", "   ", "\t\n"} {
		value := blank
		if got := encryptedContentReasoningSignature(&value); got != "" {
			t.Fatalf("blank encrypted_content %q = %q, want absent", blank, got)
		}
	}
}

// Whitespace is never stripped from a value and detection is by exact prefix: a padded
// provider tag does not match its own known prefix, so it is an unidentifiable opaque
// blob and is treated as an OpenAI ciphertext with every original byte preserved.
func TestEncryptedContentReasoningSignatureKeepsExactBytes(t *testing.T) {
	padded := "  " + model.TagGeminiThoughtSignature("gemini-blob") + "  "
	if model.HasProviderReasoningTag(&padded) {
		t.Fatalf("precondition: a padded tag must not match a known provider prefix, got %q", padded)
	}

	got := encryptedContentReasoningSignature(&padded)
	raw, ok := model.OpenAIEncryptedContent(&got)
	if !ok {
		t.Fatalf("padded blob was not treated as an opaque OpenAI ciphertext, got %q", got)
	}
	if raw != padded {
		t.Fatalf("padded blob payload = %q, want the original bytes %q", raw, padded)
	}
}

// The item converter applies the same classification on the reasoning-item path.
func TestConvertItemToMessageSourceTagsEncryptedContent(t *testing.T) {
	ciphertext := "opaque-openai-ciphertext"
	claudeEcho := "claude-signature-for-item-path"
	geminiTagged := model.TagGeminiThoughtSignature("gemini-item-path")
	alreadyTagged := model.TagOpenAIEncryptedContent("gAAAAABalready")

	testCases := []struct {
		name  string
		value string
		check func(t *testing.T, signature *string)
	}{
		{
			name:  "opaque ciphertext becomes openai tagged",
			value: ciphertext,
			check: func(t *testing.T, signature *string) {
				raw, ok := model.OpenAIEncryptedContent(signature)
				if !ok || raw != ciphertext {
					t.Fatalf("signature = %#v, want OpenAI-tagged %q", signature, ciphertext)
				}
			},
		},
		{
			name:  "claude echo decodes to bare",
			value: reasoningSigClaudeEchoPrefix + claudeEcho,
			check: func(t *testing.T, signature *string) {
				if signature == nil || *signature != claudeEcho {
					t.Fatalf("signature = %#v, want bare %q", signature, claudeEcho)
				}
			},
		},
		{
			name:  "gemini tag preserved",
			value: geminiTagged,
			check: func(t *testing.T, signature *string) {
				if raw, ok := model.GeminiThoughtSignature(signature); !ok || raw != "gemini-item-path" {
					t.Fatalf("signature = %#v, want the preserved Gemini tag", signature)
				}
			},
		},
		{
			name:  "already openai tagged is not tagged twice",
			value: alreadyTagged,
			check: func(t *testing.T, signature *string) {
				if signature == nil || *signature != alreadyTagged {
					t.Fatalf("signature = %#v, want %q", signature, alreadyTagged)
				}
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			value := testCase.value
			msg, err := convertItemToMessage(&ResponsesItem{
				Type:             "reasoning",
				Summary:          []ResponsesReasoningSummary{{Type: "summary_text", Text: "thought"}},
				EncryptedContent: &value,
			})
			if err != nil {
				t.Fatalf("convertItemToMessage: %v", err)
			}
			if msg == nil {
				t.Fatal("expected a message")
			}
			testCase.check(t, msg.ReasoningSignature)
		})
	}
}

// The reasoning-then-tool-call path (convertInputToMessages) writes the signature
// through pendingReasoningSignature; it must classify identically.
func TestConvertInputToMessagesSourceTagsEncryptedContent(t *testing.T) {
	ciphertext := "opaque-openai-ciphertext-for-toolcall"
	claudeEcho := "claude-signature-for-toolcall-path"
	alreadyTagged := model.TagOpenAIEncryptedContent("gAAAAABalready-toolcall")

	testCases := []struct {
		name  string
		value string
		check func(t *testing.T, signature *string)
	}{
		{
			name:  "opaque ciphertext becomes openai tagged",
			value: ciphertext,
			check: func(t *testing.T, signature *string) {
				raw, ok := model.OpenAIEncryptedContent(signature)
				if !ok || raw != ciphertext {
					t.Fatalf("signature = %#v, want OpenAI-tagged %q", signature, ciphertext)
				}
			},
		},
		{
			name:  "claude echo decodes to bare",
			value: reasoningSigClaudeEchoPrefix + claudeEcho,
			check: func(t *testing.T, signature *string) {
				if signature == nil || *signature != claudeEcho {
					t.Fatalf("signature = %#v, want bare %q", signature, claudeEcho)
				}
			},
		},
		{
			name:  "already openai tagged is not tagged twice",
			value: alreadyTagged,
			check: func(t *testing.T, signature *string) {
				if signature == nil || *signature != alreadyTagged {
					t.Fatalf("signature = %#v, want %q", signature, alreadyTagged)
				}
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			value := testCase.value
			messages, err := convertInputToMessages(&ResponsesInput{Items: []ResponsesItem{
				{
					Type:             "reasoning",
					Summary:          []ResponsesReasoningSummary{{Type: "summary_text", Text: "thought"}},
					EncryptedContent: &value,
				},
				{Type: "function_call", CallID: "call_1", Name: "lookup", Arguments: ptr(`{"q":"x"}`)},
			}})
			if err != nil {
				t.Fatalf("convertInputToMessages: %v", err)
			}
			if len(messages) != 1 || len(messages[0].ToolCalls) != 1 {
				t.Fatalf("expected one merged assistant tool-call turn, got %#v", messages)
			}
			testCase.check(t, messages[0].ReasoningSignature)
		})
	}
}

// The raw native Responses input path is not touched: a bare ciphertext in the client
// body stays byte-identical, so an OpenAI-native replay still reaches a Responses
// upstream unmodified.
func TestConvertToInternalRequestKeepsRawInputUnchanged(t *testing.T) {
	raw := `[{"type":"reasoning","encrypted_content":"opaque-ciphertext","summary":[]},` +
		`{"type":"function_call_output","call_id":"call_1","output":"ok"}]`
	request := &ResponsesRequest{
		Model: "gpt-5.5",
		Input: ResponsesInput{Items: []ResponsesItem{{
			Type:             "reasoning",
			EncryptedContent: ptr("opaque-ciphertext"),
		}}},
	}
	request.Input.Raw = json.RawMessage(raw)

	internal, err := convertToInternalRequest(request)
	if err != nil {
		t.Fatalf("convertToInternalRequest: %v", err)
	}
	if string(internal.ResponsesInputRaw) != raw {
		t.Fatalf("raw input rewritten:\n got: %s\nwant: %s", string(internal.ResponsesInputRaw), raw)
	}
	if len(internal.Messages) != 1 || internal.Messages[0].ReasoningSignature == nil {
		t.Fatalf("expected the decoded reasoning message too, got %#v", internal.Messages)
	}
	if _, ok := model.OpenAIEncryptedContent(internal.Messages[0].ReasoningSignature); !ok {
		t.Fatalf("decoded message signature must be OpenAI-tagged, got %q", *internal.Messages[0].ReasoningSignature)
	}
}

func TestResponsesCompactionTriggerClassification(t *testing.T) {
	const marker = `{"type":"compaction_trigger"}`
	const msg = `{"type":"message","role":"user","content":"compaction_trigger"}`
	for _, tc := range []struct {
		input         string
		pure, trigger bool
	}{
		{"[" + marker + "]", true, true},
		{"[" + msg + "," + marker + "]", false, true},
		{`[{"type":"compaction_trigger","extra":true}]`, false, true},
		{`"compaction_trigger"`, false, false},
		{"[" + msg + "]", false, false},
		{`[{"type":"message","role":"user","content":[{"type":"compaction_trigger"}]}]`, false, false},
		{`[{"type":"compaction","encrypted_content":"previous"},` + msg + "]", false, false},
		{`[{"type":"compaction_summary","encrypted_content":"previous"},` + msg + "]", false, false},
	} {
		var req ResponsesRequest
		if err := json.Unmarshal([]byte(`{"model":"fixture","instructions":"be terse","input":`+tc.input+"}"), &req); err != nil {
			t.Fatal(err)
		}
		in, err := convertToInternalRequest(&req)
		if err != nil {
			t.Fatal(err)
		}
		if in.IsPureResponsesCompactionTrigger() != tc.pure || in.IsResponsesCompactionTrigger() != tc.trigger {
			t.Fatalf("input %s: pure=%v trigger=%v", tc.input, in.IsPureResponsesCompactionTrigger(), in.IsResponsesCompactionTrigger())
		}
	}
}
