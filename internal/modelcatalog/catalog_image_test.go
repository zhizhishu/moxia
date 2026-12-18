package modelcatalog

import "testing"

func TestImageCapabilitiesByDeployment(t *testing.T) {
	for _, tc := range []struct {
		id         string
		want       bool
		resolution string
		extended   bool
	}{
		{"models/gemini-nano-banana-3", true, "8K", false},
		{"gemini-nano-banana-2.1", true, "", false},
		{"gpt-image-2-2026-04-21", true, "3840x2160", false},
		{"OPENAI/GPT-IMAGE-2.5-FLARE-2026-09-08", true, "3840x2160", true},
		{"gpt-image-2.6-sunburst", true, "3840x2160", true},
		{"gpt-image-2.6-sunburst-custom", false, "", false},
		{"gpt-6.3-astra", false, "", false},
		{"gemini-4-neon", false, "", false},
	} {
		c, ok := LookupImageCapabilities(tc.id)
		if ok != tc.want || c.MaxResolution != tc.resolution || c.XHighMax != tc.extended {
			t.Errorf("%s: %+v, %v", tc.id, c, ok)
		}
	}
	b, _ := LookupImageCapabilities("gemini-nano-banana-3")
	if !b.HardMask || !b.Upscale || !b.Transparent || !b.SVG || b.GIF {
		t.Fatalf("banana 3: %+v", b)
	}
	for _, id := range []string{"gemini-4-neon", "gpt-6.3-astra"} {
		if meta, ok := Lookup(id); !ok || !meta.Reasoning || meta.ImageGeneration {
			t.Errorf("%s: %+v", id, meta)
		}
	}
}
