package model

import "testing"

func TestNormalizeAnthropicModelAlias(t *testing.T) {
	tests := map[string]string{
		"opus[1m]":               "claude-opus-4-8",
		"claude-opus-4-7":        "claude-opus-4-8",
		"claude-opus-4-7[1m]":    "claude-opus-4-8",
		"claude-opus-4-8[1m]":    "claude-opus-4-8",
		"claude-sonnet-4-5[1m]":  "claude-sonnet-4-5",
		"claude-sonnet-4-5":      "claude-sonnet-4-5",
		"custom-claude-opus-4-7": "custom-claude-opus-4-7",
	}
	for input, want := range tests {
		if got := NormalizeAnthropicModelAlias(input); got != want {
			t.Fatalf("NormalizeAnthropicModelAlias(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAnthropicModelAliasCandidatesPreferFullOneMillionAlias(t *testing.T) {
	tests := map[string][]string{
		"opus[1m]":               {"claude-opus-4-8[1m]", "claude-opus-4-8"},
		"claude-opus-4-8[1m]":    {"claude-opus-4-8", "opus[1m]"},
		"claude-opus-4-7[1m]":    {"claude-opus-4-8[1m]", "claude-opus-4-8", "opus[1m]"},
		"claude-opus-4-7":        {"claude-opus-4-8"},
		"claude-sonnet-4-5[1m]":  {"claude-sonnet-4-5"},
		"claude-sonnet-4-5":      nil,
		"custom-claude-opus-4-7": nil,
	}
	for input, want := range tests {
		got := AnthropicModelAliasCandidates(input)
		if len(got) != len(want) {
			t.Fatalf("AnthropicModelAliasCandidates(%q) = %#v, want %#v", input, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("AnthropicModelAliasCandidates(%q) = %#v, want %#v", input, got, want)
			}
		}
	}
}

func TestAnthropicRequestWantsOneMillionBetaSurvivesNormalizedModel(t *testing.T) {
	req := &InternalLLMRequest{Model: "claude-opus-4-8"}
	if AnthropicRequestWantsOneMillionBeta(req) {
		t.Fatalf("plain claude-opus-4-8 should not imply 1m beta")
	}
	req.TransformOptions.AnthropicOneMillionBeta = true
	if !AnthropicRequestWantsOneMillionBeta(req) {
		t.Fatalf("explicit transform option should keep 1m beta after model normalization")
	}
}

// TestAnthropicClaudeCodeBetasExactOrder pins the Claude CLI 2.1.337 wire order token
// by token, not just membership: a reordering is a different request shape. Twelve
// betas, effort last. The 1M variant is the same list with context-1m-2025-08-07 inserted
// immediately after context-management-2025-06-27.
func TestAnthropicClaudeCodeBetasExactOrder(t *testing.T) {
	wantBase := []string{
		"claude-code-20250219",
		"interleaved-thinking-2025-05-14",
		"context-management-2025-06-27",
		"thinking-token-count-2026-05-13",
		"prompt-caching-scope-2026-01-05",
		"mid-conversation-system-2026-04-07",
		"per-turn-control-2026-07-01",
		"mid-conversation-tool-changes-2026-07-01",
		"inline-tools-2026-09-15",
		"advisor-tool-2026-03-01",
		"advanced-tool-use-2025-11-20",
		"effort-2025-11-24",
	}
	if got := AnthropicClaudeCodeBetas(false); !equalStrings(got, wantBase) {
		t.Fatalf("base beta order mismatch:\n got=%v\nwant=%v", got, wantBase)
	}
	wantOneMillion := make([]string, 0, len(wantBase)+1)
	wantOneMillion = append(wantOneMillion, wantBase[:3]...)
	wantOneMillion = append(wantOneMillion, AnthropicOneMillionBeta)
	wantOneMillion = append(wantOneMillion, wantBase[3:]...)
	got := AnthropicClaudeCodeBetas(true)
	if !equalStrings(got, wantOneMillion) {
		t.Fatalf("1M beta order mismatch:\n got=%v\nwant=%v", got, wantOneMillion)
	}
	if got[2] != "context-management-2025-06-27" || got[3] != AnthropicOneMillionBeta {
		t.Fatalf("context-1m must sit immediately after context-management: %v", got)
	}
}

func TestStripClaudeBetaFlags(t *testing.T) {
	betas := []string{
		"claude-code-20250219",
		"interleaved-thinking-2025-05-14",
		"prompt-caching-scope-2026-01-05",
		"mid-conversation-system-2026-04-07",
		"effort-2025-11-24",
	}

	// Empty stripCSV must return the input verbatim (default OFF = faithful passthrough).
	if got := StripClaudeBetaFlags(betas, ""); !equalStrings(got, betas) {
		t.Fatalf("empty stripCSV must return betas unchanged: got=%#v want=%#v", got, betas)
	}
	if got := StripClaudeBetaFlags(betas, "   "); !equalStrings(got, betas) {
		t.Fatalf("whitespace-only stripCSV must return betas unchanged: got=%#v want=%#v", got, betas)
	}

	// Stripping the the relay-tripping flag removes exactly it and preserves the order
	// of the rest.
	got := StripClaudeBetaFlags(betas, "prompt-caching-scope-2026-01-05")
	want := []string{
		"claude-code-20250219",
		"interleaved-thinking-2025-05-14",
		"mid-conversation-system-2026-04-07",
		"effort-2025-11-24",
	}
	if !equalStrings(got, want) {
		t.Fatalf("strip prompt-caching-scope: got=%#v want=%#v", got, want)
	}
	if containsString(got, "prompt-caching-scope-2026-01-05") {
		t.Fatalf("stripped flag must be gone: %#v", got)
	}

	// Multiple comma-separated flags with surrounding whitespace and an empty entry.
	got = StripClaudeBetaFlags(betas, " prompt-caching-scope-2026-01-05 , ,effort-2025-11-24")
	want = []string{
		"claude-code-20250219",
		"interleaved-thinking-2025-05-14",
		"mid-conversation-system-2026-04-07",
	}
	if !equalStrings(got, want) {
		t.Fatalf("strip multiple flags: got=%#v want=%#v", got, want)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
