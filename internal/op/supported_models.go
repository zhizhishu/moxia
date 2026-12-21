package op

import (
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func SupportedModelsList(value string) []string {
	seen := make(map[string]struct{})
	models := make([]string, 0)
	for _, part := range strings.Split(value, ",") {
		name := dbmodel.CleanOneMillionCapabilityModelName(part)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		models = append(models, name)
	}
	return models
}

func IsModelSupported(supportedModels string, modelName string) bool {
	modelName = strings.TrimSpace(modelName)
	if strings.TrimSpace(supportedModels) == "" {
		return true
	}
	if modelName == "" {
		return false
	}
	requested := dbmodel.CleanOneMillionCapabilityModelName(modelName)
	for part := range strings.SplitSeq(supportedModels, ",") {
		name := dbmodel.CleanOneMillionCapabilityModelName(part)
		if name != "" && strings.EqualFold(dbmodel.CleanOneMillionCapabilityModelName(name), requested) {
			return true
		}
	}

	// Preserve list deduplication on alias misses, but expand the request only once.
	var requestAliases []string
	for _, name := range SupportedModelsList(supportedModels) {
		if requestAliases == nil {
			requestAliases = modelSupportAliases(requested)
		}
		if aliasSetIntersects(modelSupportAliases(dbmodel.CleanOneMillionCapabilityModelName(name)), requestAliases) {
			return true
		}
	}
	return false
}

func modelSupportAliases(modelName string) []string {
	seen := make(map[string]struct{})
	aliases := make([]string, 0, 4)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		aliases = append(aliases, value)
	}

	add(modelName)
	add(transformermodel.NormalizeAnthropicModelAlias(modelName))
	for _, candidate := range transformermodel.AnthropicModelAliasCandidates(modelName) {
		add(candidate)
	}
	return aliases
}

func aliasSetIntersects(left []string, right []string) bool {
	for _, l := range left {
		for _, r := range right {
			if strings.EqualFold(l, r) {
				return true
			}
		}
	}
	return false
}
