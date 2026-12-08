package model

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/utils/xstrings"
)

// CleanOneMillionCapabilityModelName removes old UI-facing 1M suffix aliases.
// 1M is a channel capability (AnthropicContext1M), not part of the public model
// name that is shown in model pools, access plans, or channel selections.
//
// Uses the single shared [1m] rule (transformermodel.StripOneMillionSuffix:
// trailing, case-insensitive, repeated). Claude names go through the same alias
// normalisation as requests (opus[1m] -> claude-opus-4-8, fable[1m] ->
// claude-fable-5); any other name just loses the trailing suffix.
func CleanOneMillionCapabilityModelName(modelName string) string {
	trimmed := strings.TrimSpace(modelName)
	if trimmed == "" {
		return ""
	}
	base, hadSuffix := stripChannelOneMillionSuffix(trimmed)
	if !hadSuffix {
		return trimmed
	}
	lower := strings.ToLower(base)
	switch lower {
	case "opus", "claude-opus", "claude-opus-4-7", "claude-opus-4.7", "claude-opus-4-8", "claude-opus-4.8":
		return "claude-opus-4-8"
	case "fable":
		return "claude-fable-5"
	}
	return base
}

// ModelNameWantsAnthropicContext1M: same rule as the request path
// (transformermodel.AnthropicModelWantsOneMillionBeta) so a channel model list
// entry and a request model agree on what "wants 1M" means. Haiku never does.
func ModelNameWantsAnthropicContext1M(modelName string) bool {
	base, hadSuffix := stripChannelOneMillionSuffix(modelName)
	lower := strings.ToLower(base)
	claude := strings.Contains(lower, "claude") || lower == "opus" || lower == "sonnet" || lower == "fable"
	return hadSuffix && claude && !strings.Contains(lower, "haiku")
}

// Mirror the request suffix contract without depending on the transformer layer.
func stripChannelOneMillionSuffix(modelName string) (string, bool) {
	trimmed := strings.TrimSpace(modelName)
	base := trimmed
	stripped := false
	for len(base) > len("[1m]") && strings.EqualFold(base[len(base)-len("[1m]"):], "[1m]") {
		base = strings.TrimSpace(base[:len(base)-len("[1m]")])
		stripped = true
	}
	if base == "" {
		return trimmed, false
	}
	return base, stripped
}

func ModelNamesWantAnthropicContext1M(modelNames []string) bool {
	for _, modelName := range modelNames {
		if ModelNameWantsAnthropicContext1M(modelName) {
			return true
		}
	}
	return false
}

// NormalizeChannelModelNames trims and de-duplicates model names while
// preserving the administrator's ordering. Model selection is an authorization
// surface, so callers should never merge discovered provider catalogs here.
func NormalizeChannelModelNames(modelNames []string) []string {
	seen := make(map[string]struct{}, len(modelNames))
	result := make([]string, 0, len(modelNames))
	for _, modelName := range modelNames {
		name := CleanOneMillionCapabilityModelName(modelName)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, name)
	}
	return result
}

// ModelMapping is a channel's model_mapping: client-visible name -> upstream name.
type ModelMapping = map[string]string

// NormalizeModelMapping trims both sides of every model_mapping entry and drops the
// entries left empty on either side. Nil in, nil out; a non-nil input always yields a
// non-nil map. Nothing else is touched (no case folding, no second hop, no merging).
func NormalizeModelMapping(raw ModelMapping) ModelMapping {
	if raw == nil {
		return nil
	}
	normalized := make(ModelMapping, len(raw))
	for clientName, upstreamName := range raw {
		client := strings.TrimSpace(clientName)
		upstream := strings.TrimSpace(upstreamName)
		if client == "" || upstream == "" {
			continue
		}
		normalized[client] = upstream
	}
	return normalized
}

// ChannelSelectedModelNames returns the models explicitly enabled by an
// administrator. The legacy Model/CustomModel CSV fields remain as the
// compatibility view for old databases and older UI payloads.
func ChannelSelectedModelNames(channel Channel) []string {
	if len(channel.SelectedModels) > 0 {
		return NormalizeChannelModelNames(channel.SelectedModels)
	}
	return NormalizeChannelModelNames(xstrings.SplitTrimCompact(",", channel.Model, channel.CustomModel))
}

// ChannelDiscoveredModelNames returns synced upstream catalog candidates. These
// names are intentionally not callable until copied into SelectedModels.
func ChannelDiscoveredModelNames(channel Channel) []string {
	return NormalizeChannelModelNames(channel.DiscoveredModels)
}

func SplitChannelModelCSV(values ...string) []string {
	return NormalizeChannelModelNames(xstrings.SplitTrimCompact(",", values...))
}
