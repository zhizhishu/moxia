package price

import "testing"

func TestDisplayLimitSnapshotAliases(t *testing.T) {
	for name, want := range map[string]int{
		"claude-opus-5.5":                    1_000_000,
		"claude-opus-5-5-xhigh":              1_000_000,
		"anthropic:claude-opus-5.5:thinking": 1_000_000,
		"claude-fable-5.2":                   1_000_000,
		"gpt-6.3-astra":                      1_050_000,
		"gpt-6.3-astra-xhigh":                1_050_000,
		"openai/gpt-6-3-astra-max-thinking":  1_050_000,
	} {
		got, source := DisplayLimit(name)
		if got.Context != want || source == "estimate" {
			t.Errorf("%s: got %+v (%s), want catalog limit %d", name, got, source, want)
		}
	}
}

func TestDisplayLimitExactBeforeAliases(t *testing.T) {
	live := map[string]ModelLimit{"openai/gpt-6.3-astra": {Context: 999, Output: 42}}
	builtin := map[string]ModelLimit{"openai/gpt-6.3-astra-high": {Context: 123}}
	if got, source := resolveDisplayLimit("gpt-6.3-astra-high", live, builtin); got.Context != 123 || source != "snapshot" {
		t.Fatal("live alias shadowed exact snapshot:", got, source)
	}
	for _, suffix := range []string{"", "-medium", "-low", "-minimal", "-none", ":thinking-xhigh"} {
		got, source := resolveDisplayLimit("gpt-6-3-astra"+suffix, live, builtin)
		if got != live["openai/gpt-6.3-astra"] || source != "models.dev" {
			t.Errorf("suffix %q: got %+v (%s)", suffix, got, source)
		}
	}
}
