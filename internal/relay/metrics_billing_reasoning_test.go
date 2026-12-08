package relay

import (
	"math"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// withTestOutputPrice installs a deterministic output price for one test model and
// removes the override afterwards (the built-in price table is process-global).
func withTestOutputPrice(t *testing.T, modelName string, output float64) {
	t.Helper()
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 1, Output: output})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })
}

// Gemini's converter keeps usageMetadata.candidatesTokenCount in CompletionTokens and
// thoughtsTokenCount in CompletionTokensDetails.ReasoningTokens, marking
// SeparateReasoningTokens=true (internal/transformer/outbound/gemini/messages_response.go).
// Billing must charge both columns exactly once — mirrors new-api's
// relaykit/dto/billing_usage.go:333-344 canonicalGeminiUsage (candidates + thoughts).
func TestBillingGeminiSeparateReasoningBilledOnce(t *testing.T) {
	const modelName = "gemini-separate-reasoning-billing-test"
	withTestOutputPrice(t, modelName, 2)

	m := NewRelayMetrics(0, 0, "", modelName, nil)
	m.SetInternalResponse(&transformerModel.InternalLLMResponse{Usage: &transformerModel.Usage{
		PromptTokens:     10,
		CompletionTokens: 7,
		CompletionTokensDetails: &transformerModel.CompletionTokensDetails{
			ReasoningTokens:        120,
			ReasoningTokensPresent: true,
		},
		SeparateReasoningTokens: true,
	}}, modelName)

	want := (7.0 + 120.0) * 2 * 1e-6
	if math.Abs(m.BillingSnapshot.FinalOutputCost-want) > 1e-12 || math.Abs(m.Stats.OutputCost-want) > 1e-12 {
		t.Fatalf("output cost = %v / %v, want %v (candidates 7 + thoughts 120)", m.BillingSnapshot.FinalOutputCost, m.Stats.OutputCost, want)
	}
	// Raw separate accounting is preserved: the logged completion count is still the
	// candidates column; thoughts remain in the details block.
	if m.Stats.OutputToken != 7 || m.Stats.InputToken != 10 {
		t.Fatalf("raw token accounting changed: in=%d out=%d, want 10/7", m.Stats.InputToken, m.Stats.OutputToken)
	}
	if m.usageEstimated {
		t.Fatal("upstream-reported usage must not be marked as a local estimate")
	}
}

// Negative controls for the add-back: only the parallel (separate) reporting shape may
// add thoughts. An inclusive upstream already counts reasoning inside CompletionTokens,
// and a missing details block / zero count carries nothing to add.
func TestBillingReasoningBilledOnlyWhenSeparateAndPresent(t *testing.T) {
	const modelName = "gemini-reasoning-negative-billing-test"
	withTestOutputPrice(t, modelName, 2)

	cases := []struct {
		name  string
		usage *transformerModel.Usage
		want  float64
	}{
		{
			name: "inclusive upstream already counts reasoning inside completion",
			usage: &transformerModel.Usage{
				CompletionTokens:        127,
				CompletionTokensDetails: &transformerModel.CompletionTokensDetails{ReasoningTokens: 120, ReasoningTokensPresent: true},
			},
			want: 127,
		},
		{
			name:  "separate flag without a details block",
			usage: &transformerModel.Usage{CompletionTokens: 7, SeparateReasoningTokens: true},
			want:  7,
		},
		{
			name: "separate flag with an explicit zero reasoning count",
			usage: &transformerModel.Usage{
				CompletionTokens:        7,
				CompletionTokensDetails: &transformerModel.CompletionTokensDetails{ReasoningTokens: 0, ReasoningTokensPresent: true},
				SeparateReasoningTokens: true,
			},
			want: 7,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewRelayMetrics(0, 0, "", modelName, nil)
			m.SetInternalResponse(&transformerModel.InternalLLMResponse{Usage: tc.usage}, modelName)
			want := tc.want * 2 * 1e-6
			if math.Abs(m.Stats.OutputCost-want) > 1e-12 {
				t.Fatalf("output cost = %v, want %v (%v tokens)", m.Stats.OutputCost, want, tc.want)
			}
		})
	}
}

// A thinking-only Gemini turn: candidatesTokenCount=0 and no visible content, so the
// local estimate cannot produce a count. The separate thoughts column is the only
// billable output and must still be charged (dropping it would under-bill the request).
func TestBillingGeminiThinkingOnlyUsageBillsThoughts(t *testing.T) {
	const modelName = "gemini-thinking-only-billing-test"
	withTestOutputPrice(t, modelName, 2)

	m := NewRelayMetrics(0, 0, "", modelName, nil)
	m.SetInternalResponse(&transformerModel.InternalLLMResponse{Usage: &transformerModel.Usage{
		PromptTokens:     3,
		CompletionTokens: 0,
		CompletionTokensDetails: &transformerModel.CompletionTokensDetails{
			ReasoningTokens:        120,
			ReasoningTokensPresent: true,
		},
		SeparateReasoningTokens: true,
	}}, modelName)

	want := 120.0 * 2 * 1e-6
	if math.Abs(m.Stats.OutputCost-want) > 1e-12 {
		t.Fatalf("output cost = %v, want %v", m.Stats.OutputCost, want)
	}
	if m.usageEstimated {
		t.Fatal("an empty response must not be marked as a local estimate")
	}
}

// estimatedBillingMetrics runs one local-estimate billing pass for the given visible
// answer and reasoning text (either may be empty) with a freshly supplied usage block.
func estimatedBillingMetrics(t *testing.T, modelName, answer, reasoning string, usage *transformerModel.Usage) *RelayMetrics {
	t.Helper()
	msg := &transformerModel.Message{Role: "assistant"}
	if answer != "" {
		msg.Content = transformerModel.MessageContent{Content: &answer}
	}
	if reasoning != "" {
		msg.ReasoningContent = &reasoning
	}
	m := NewRelayMetrics(0, 0, "", modelName, nil)
	m.SetInternalResponse(&transformerModel.InternalLLMResponse{
		Usage:   usage,
		Choices: []transformerModel.Choice{{Index: 0, Message: msg}},
	}, modelName)
	if !m.usageEstimated {
		t.Fatalf("expected a local completion estimate, got none (out=%d)", m.Stats.OutputToken)
	}
	return m
}

// When the upstream reported an authoritative positive thought count, the local
// estimate must cover only the visible/tool text and keep the separate flag: the
// thought text may be absent (includeThoughts=false) or a truncated summary of any
// length, so estimating it would be wrong and clearing the flag would lose the
// upstream's count. Billing must add that count exactly once.
func TestBillingLocalEstimateKeepsAuthoritativeSeparateReasoning(t *testing.T) {
	const modelName = "gemini-estimated-separate-reasoning-test"
	withTestOutputPrice(t, modelName, 2)

	const reasoningTokens = 120
	newUsage := func() *transformerModel.Usage {
		return &transformerModel.Usage{
			PromptTokens:            5,
			CompletionTokens:        0,
			CompletionTokensDetails: &transformerModel.CompletionTokensDetails{ReasoningTokens: reasoningTokens, ReasoningTokensPresent: true},
			SeparateReasoningTokens: true,
		}
	}
	answer := "The answer is 42."
	visibleOnly := estimatedBillingMetrics(t, modelName, answer, "", newUsage())
	shortSummary := estimatedBillingMetrics(t, modelName, answer, "brief thought", newUsage())
	longSummary := estimatedBillingMetrics(t, modelName, answer, strings.Repeat("a long truncated thinking summary ", 50), newUsage())

	if visibleOnly.Stats.OutputToken == 0 {
		t.Fatal("visible text must be estimated")
	}
	if shortSummary.Stats.OutputToken != visibleOnly.Stats.OutputToken || longSummary.Stats.OutputToken != visibleOnly.Stats.OutputToken {
		t.Fatalf("thought text leaked into the local estimate: visible=%d short=%d long=%d",
			visibleOnly.Stats.OutputToken, shortSummary.Stats.OutputToken, longSummary.Stats.OutputToken)
	}

	want := (float64(visibleOnly.Stats.OutputToken) + reasoningTokens) * 2 * 1e-6
	for _, tc := range []struct {
		name   string
		metric *RelayMetrics
	}{
		{"visible_only", visibleOnly},
		{"short_reasoning_summary", shortSummary},
		{"long_reasoning_summary", longSummary},
	} {
		if math.Abs(tc.metric.Stats.OutputCost-want) > 1e-12 {
			t.Fatalf("%s: output cost = %v, want %v (visible estimate %d + authoritative thoughts %d billed once)",
				tc.name, tc.metric.Stats.OutputCost, want, visibleOnly.Stats.OutputToken, reasoningTokens)
		}
		raw := tc.metric.InternalResponse.Usage
		if raw == nil || !raw.SeparateReasoningTokens || raw.CompletionTokensDetails == nil || raw.CompletionTokensDetails.ReasoningTokens != reasoningTokens {
			t.Fatalf("%s: raw upstream usage was rewritten: %+v", tc.name, raw)
		}
	}
}

// Without a positive separate count there is nothing authoritative to add back, so
// the existing whole-text estimate (visible + reasoning text) must be preserved and
// must not gain a second reasoning charge.
func TestBillingLocalEstimateWholeTextWithoutSeparateCount(t *testing.T) {
	const modelName = "gemini-estimated-no-separate-count-test"
	withTestOutputPrice(t, modelName, 2)

	answer := "The answer is 42."
	thought := strings.Repeat("reasoning text that only the fallback should count ", 20)
	zeroReasoningUsage := func() *transformerModel.Usage {
		return &transformerModel.Usage{
			PromptTokens:            5,
			CompletionTokens:        0,
			CompletionTokensDetails: &transformerModel.CompletionTokensDetails{ReasoningTokens: 0, ReasoningTokensPresent: true},
			SeparateReasoningTokens: true,
		}
	}

	wholeText := estimatedBillingMetrics(t, modelName, answer, thought, zeroReasoningUsage())
	visibleOnly := estimatedBillingMetrics(t, modelName, answer, "", zeroReasoningUsage())
	if wholeText.Stats.OutputToken <= visibleOnly.Stats.OutputToken {
		t.Fatalf("fallback must estimate the reasoning text too: whole=%d visible=%d",
			wholeText.Stats.OutputToken, visibleOnly.Stats.OutputToken)
	}
	want := float64(wholeText.Stats.OutputToken) * 2 * 1e-6
	if math.Abs(wholeText.Stats.OutputCost-want) > 1e-12 {
		t.Fatalf("whole-text estimate %d billed as %v, want %v (no separate count to add)",
			wholeText.Stats.OutputToken, wholeText.Stats.OutputCost, want)
	}

	// A nil details block is the same "no separate count" shape and keeps the fallback.
	nilDetails := estimatedBillingMetrics(t, modelName, answer, thought, &transformerModel.Usage{
		PromptTokens:            5,
		CompletionTokens:        0,
		SeparateReasoningTokens: true,
	})
	if nilDetails.Stats.OutputToken != wholeText.Stats.OutputToken || math.Abs(nilDetails.Stats.OutputCost-want) > 1e-12 {
		t.Fatalf("nil-details fallback = %d tokens / %v cost, want %d / %v",
			nilDetails.Stats.OutputToken, nilDetails.Stats.OutputCost, wholeText.Stats.OutputToken, want)
	}
}
