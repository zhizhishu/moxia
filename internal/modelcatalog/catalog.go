// Package modelcatalog contains shared capability hints for explicitly registered models.
// It does not select channels, grant model access, rewrite model IDs, or choose wire fields.
package modelcatalog

import (
	"strings"
	"time"
)

// Metadata is descriptive only. An empty Tokenizer means it is unknown; a family
// match is not evidence that a model uses another model's tokenizer.
type Metadata struct {
	Family          string
	ImageGeneration bool
	Reasoning       bool
	Tokenizer       string
}

var entries = map[string]Metadata{
	"gpt-6.3-astra":                     {Family: "openai", Reasoning: true},
	"gpt-6.3-astra-healthcare":          {Family: "openai", Reasoning: true},
	"gemini-4-neon":                     {Family: "google", Reasoning: true},
	"gemini-nano-banana-3":              {Family: "google", ImageGeneration: true, Reasoning: true},
	"gemini-nano-banana-2.1":            {Family: "google", ImageGeneration: true},
	"gpt-image-2-2026-04-21":            {Family: "openai", ImageGeneration: true},
	"gpt-image-2.5-sunburst":            {Family: "openai", ImageGeneration: true},
	"gpt-image-2.5-sunburst-2026-09-08": {Family: "openai", ImageGeneration: true},
	"gpt-image-2.5-flare":               {Family: "openai", ImageGeneration: true},
	"gpt-image-2.5-flare-2026-09-08":    {Family: "openai", ImageGeneration: true},
	"gpt-image-2.6-sunburst":            {Family: "openai", ImageGeneration: true},
	"gpt-image-2.6-flare":               {Family: "openai", ImageGeneration: true},
	"gpt-6.2-astra":                     {Family: "openai", Reasoning: true},
	"gpt-6.2-sol":                       {Family: "openai", Reasoning: true},
	"gemini-3.8-flash":                  {Family: "google", Reasoning: true},
	"gemini-4-argon":                    {Family: "google", Reasoning: true},
	"gemini-4-carbon":                   {Family: "google", Reasoning: true},
	"gemini-4-hydrogen":                 {Family: "google", Reasoning: true},
	"gpt-image-2":                       {Family: "openai", ImageGeneration: true},
	"gpt-image-2.5":                     {Family: "openai", ImageGeneration: true},
	"gpt-image-2.6":                     {Family: "openai", ImageGeneration: true},
	"doubao-seedream-5-0-pro-260628":    {Family: "bytedance", ImageGeneration: true},
	"doubao-seedream-5-0-lite-260128":   {Family: "bytedance", ImageGeneration: true},
	"doubao-seedream-5-0-flash-260915":  {Family: "bytedance", ImageGeneration: true},
	"doubao-seedream-5-0-260128":        {Family: "bytedance", ImageGeneration: true},
	"doubao-seedream-5-5-261028":        {Family: "bytedance", ImageGeneration: true},
	"imagen-4.0-generate-001":           {Family: "google", ImageGeneration: true},
	"imagen-4.0-ultra-generate-001":     {Family: "google", ImageGeneration: true},
	"imagen-4.0-fast-generate-001":      {Family: "google", ImageGeneration: true},
}

// ImageCapabilities describes the registered deployment, not access or routing.
// Empty sizes and false flags are not advertised (unknown or unsupported).
type ImageCapabilities struct {
	MaxResolution string `json:"max_resolution,omitempty"`
	Transparent   bool   `json:"transparent,omitempty"`
	HardMask      bool   `json:"hard_mask,omitempty"`
	Upscale       bool   `json:"upscale,omitempty"`
	SVG           bool   `json:"svg,omitempty"`
	GIF           bool   `json:"gif,omitempty"`
	XHighMax      bool   `json:"xhigh_max,omitempty"`
}

func LookupImageCapabilities(model string) (ImageCapabilities, bool) {
	meta, ok := Lookup(model)
	if !ok || !meta.ImageGeneration {
		return ImageCapabilities{}, false
	}
	name := strings.ToLower(strings.TrimSpace(model))
	name = name[strings.LastIndexByte(name, '/')+1:]
	switch {
	case name == "gemini-nano-banana-3":
		return ImageCapabilities{MaxResolution: "8K", Transparent: true, HardMask: true, Upscale: true, SVG: true}, true
	case name == "gpt-image-2", name == "gpt-image-2-2026-04-21":
		return ImageCapabilities{MaxResolution: "3840x2160", Transparent: true}, true
	case strings.HasPrefix(name, "gpt-image-2.5"), strings.HasPrefix(name, "gpt-image-2.6"):
		return ImageCapabilities{MaxResolution: "3840x2160", Transparent: true, SVG: true, GIF: true, XHighMax: true}, true
	}
	return ImageCapabilities{}, true
}

// IsGPT62Model matches the documented GPT-6.2 Astra/Sol identifiers and date
// snapshots only. Do not assume unlisted variants share the same wire contract.
func IsGPT62Model(id string) bool {
	name := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	for _, base := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		if name == base {
			return true
		}
		if date, ok := strings.CutPrefix(name, base+"-"); ok {
			if _, err := time.Parse(time.DateOnly, date); err == nil {
				return true
			}
		}
	}
	return false
}

// IsGPT63Model matches the documented GPT-6.3 Astra identifiers and date
// snapshots only. Do not assume unlisted variants share the same wire contract.
func IsGPT63Model(id string) bool {
	name := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	for _, base := range []string{"gpt-6.3-astra-healthcare", "gpt-6.3-astra"} {
		if name == base {
			return true
		}
		if date, ok := strings.CutPrefix(name, base+"-"); ok {
			if _, err := time.Parse(time.DateOnly, date); err == nil {
				return true
			}
		}
	}
	return false
}

// IsGPT62Or63Model reports whether id is a registered GPT-6.2 or GPT-6.3 model or date snapshot.
func IsGPT62Or63Model(id string) bool {
	return IsGPT62Model(id) || IsGPT63Model(id)
}

// Lookup recognizes a model ID, including a provider path, for metadata lookup
// only. Callers must keep the original ID when storing or forwarding a request.
// In particular, -high and -xhigh are part of the full model ID here; they do not
// synthesize reasoning_effort, thinkingLevel, or a reasoning budget.
func Lookup(modelID string) (Metadata, bool) {
	name := strings.ToLower(strings.TrimSpace(modelID))
	if slash := strings.LastIndexByte(name, '/'); slash >= 0 {
		name = name[slash+1:]
	}
	if metadata, ok := entries[name]; ok {
		return metadata, true
	}
	if IsGPT62Model(name) {
		for _, base := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
			if strings.HasPrefix(name, base) {
				return entries[base], true
			}
		}
	}
	if IsGPT63Model(name) {
		for _, base := range []string{"gpt-6.3-astra-healthcare", "gpt-6.3-astra"} {
			if strings.HasPrefix(name, base) {
				return entries[base], true
			}
		}
	}
	for _, base := range []string{"gemini-4-argon", "gemini-4-carbon", "gemini-4-hydrogen"} {
		if suffix, ok := strings.CutPrefix(name, base); ok && knownGemini4Suffix(suffix) {
			return entries[base], true
		}
	}
	return Metadata{}, false
}

// These are the observed qualifier/date forms. Recognition is a family hint,
// not a claim that every combination is enabled on a channel.
func knownGemini4Suffix(suffix string) bool {
	for _, date := range []string{"-20261013", "-20261110", "-20261112"} {
		if strings.HasSuffix(suffix, date) {
			suffix = strings.TrimSuffix(suffix, date)
			break
		}
	}
	switch suffix {
	case "", "-high", "-xhigh", "-b", "-cyber-permissive":
		return true
	default:
		return false
	}
}

// SameFamily reconciles the three reference-bank labels that differ from the
// audit labels. Keep this at the comparison boundary: published family labels,
// candidate ordering and model IDs retain their existing vocabulary.
func SameFamily(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	return comparisonFamily(left) == comparisonFamily(right)
}

func comparisonFamily(family string) string {
	switch family {
	case "claude":
		return "anthropic"
	case "gpt":
		return "openai"
	case "gemini":
		return "google"
	default:
		return family
	}
}
