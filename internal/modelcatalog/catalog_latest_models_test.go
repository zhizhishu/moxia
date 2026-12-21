package modelcatalog

import "testing"

func TestNewModelFamiliesAndStrictSnapshots(t *testing.T) {
	for _, tc := range []struct{ id, family string }{
		{"gpt-6.2-astra", "openai"},
		{"gpt-6.2-sol", "openai"},
		{"openai/gpt-6.2-sol-2026-11-17", "openai"},
		{"gemini-3.8-flash", "google"},
	} {
		m, ok := Lookup(tc.id)
		if !ok || m.Family != tc.family || !m.Reasoning {
			t.Errorf("%s = %#v,%v", tc.id, m, ok)
		}
	}
	for _, bad := range []string{"gpt-6.2", "gpt-6.2-foo", "gpt-6.2-astra-preview", "gpt-6.2-astra-2026-99-99", "gpt-6.2-solids"} {
		if IsGPT62Model(bad) {
			t.Errorf("unlisted model matched %q", bad)
		}
	}
}

func TestGPT63ModelStrictSnapshots(t *testing.T) {
	for _, id := range []string{
		"gpt-6.3-astra",
		"gpt-6.3-astra-healthcare",
		"openai/gpt-6.3-astra-2026-12-15",
		" OpenAI/GPT-6.3-ASTRA-HEALTHCARE-2028-02-29 ",
	} {
		if !IsGPT63Model(id) || !IsGPT62Or63Model(id) {
			t.Errorf("registered GPT-6.3 model not recognized: %q", id)
		}
		if got, ok := Lookup(id); !ok || got.Family != "openai" || !got.Reasoning {
			t.Errorf("Lookup(%q) = %#v, %v", id, got, ok)
		}
	}
	for _, id := range []string{
		"gpt-6.3",
		"gpt-6.3-foo",
		"gpt-6.3-astra-preview",
		"gpt-6.3-astra-2026-99-99",
		"openai/gpt-6.3-astra-healthcare-2026-02-29",
	} {
		if IsGPT63Model(id) || IsGPT62Or63Model(id) {
			t.Errorf("unlisted model matched %q", id)
		}
		if got, ok := Lookup(id); ok {
			t.Errorf("Lookup(%q) unexpectedly returned %#v", id, got)
		}
	}
	if id := "openai/gpt-6.2-sol-2026-11-17"; IsGPT63Model(id) || !IsGPT62Or63Model(id) {
		t.Errorf("combined matcher must retain GPT-6.2 without classifying it as GPT-6.3: %q", id)
	}
}
