package op

import (
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
)

// ProviderTaxonomyPrefixes maps unified provider IDs to their canonical model name prefix/substring markers.
// Kept in sync with internal/price.Provider and web/src/lib/model-icons.tsx.
var ProviderTaxonomyPrefixes = map[string][]string{
	"openai":     {"gpt", "o1", "o3", "o4", "chatgpt", "text-embedding", "dall-e", "whisper", "tts"},
	"anthropic":  {"claude"},
	"google":     {"gemini", "gemma", "palm"},
	"deepseek":   {"deepseek"},
	"xai":        {"grok"},
	"alibaba":    {"qwen", "qwq", "wanx"},
	"zhipuai":    {"glm", "chatglm", "zhipu", "z-ai", "ox-", "ox_", "oxalpha", "niulai"},
	"minimax":    {"minimax", "abab"},
	"moonshotai": {"moonshot", "kimi"},
	"mistral":    {"mistral", "mixtral", "codestral", "pixtral"},
	"meta":       {"llama", "meta-llama"},
	"bytedance":  {"doubao", "skylark"},
	"baidu":      {"ernie", "wenxin"},
	"tencent":    {"hunyuan"},
	"cohere":     {"cohere", "command"},
	"microsoft":  {"phi-", "wizardlm"},
}

// IsKnownProvider returns true if the given provider ID is recognized in the taxonomy.
func IsKnownProvider(provider string) bool {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" {
		return false
	}
	_, ok := ProviderTaxonomyPrefixes[p]
	return ok
}

// normalizeModelForTaxonomy returns the path-prefix (if any) and basename for a model name.
// E.g. "openai/gpt-4o" -> pathProvider: "openai", baseModel: "gpt-4o"
// E.g. "claude-3-5-sonnet" -> pathProvider: "", baseModel: "claude-3-5-sonnet"
func normalizeModelForTaxonomy(name string) (pathProvider string, baseModel string) {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return "", ""
	}
	if idx := strings.LastIndex(lower, "/"); idx >= 0 {
		pathProvider = lower[:idx]
		if idx+1 < len(lower) {
			baseModel = lower[idx+1:]
		}
		return pathProvider, baseModel
	}
	return "", lower
}

// modelMatchesProviderPrefixes returns true if modelName matches the given provider taxonomy.
// It checks both the canonical provider prefix/path and the basename prefixes.
// Unknown providers return false.
func modelMatchesProviderPrefixes(modelName, provider string) bool {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" {
		return false
	}
	prefixes, ok := ProviderTaxonomyPrefixes[p]
	if !ok {
		return false
	}

	pathProv, baseModel := normalizeModelForTaxonomy(modelName)
	if baseModel == "" && pathProv == "" {
		return false
	}

	// 1. If model has a path provider prefix (e.g. "openai/gpt-4" or "meta-llama/Llama-3"),
	// match if path provider equals or ends with the provider key.
	if pathProv != "" {
		if pathProv == p || strings.HasSuffix(pathProv, "/"+p) || strings.HasPrefix(pathProv, p+"-") || strings.HasPrefix(pathProv, p+"_") {
			return true
		}
		if p == "meta" && (pathProv == "meta-llama" || strings.HasPrefix(pathProv, "meta-")) {
			return true
		}
	}

	// 2. Match basename against controlled prefixes.
	for _, prefix := range prefixes {
		if strings.HasPrefix(baseModel, prefix) {
			return true
		}
	}
	return false
}

// RelayLogProviderMatches checks if either the request model or actual model belongs to the given provider taxonomy.
func RelayLogProviderMatches(relayLog model.RelayLog, provider string) bool {
	if strings.TrimSpace(provider) == "" {
		return true
	}
	return modelMatchesProviderPrefixes(relayLog.ActualModelName, provider) ||
		modelMatchesProviderPrefixes(relayLog.RequestModelName, provider)
}

func relayLogProviderMatches(relayLog model.RelayLog, provider string) bool {
	return RelayLogProviderMatches(relayLog, provider)
}

// relayLogEndpointMatches reports whether a stored request_endpoint belongs to
// the requested endpoint family: an exact match, or a "<family>_<variant>" form.
// The relay stores variant endpoints as "<family>_<sub>" (e.g. gemini →
// gemini_generate_content / gemini_stream_generate_content, images →
// images_generations, videos → videos_poll), so the log filter matches by
// family rather than requiring the caller to know every stored variant.
// RelayLogEndpointMatches reports whether a stored request_endpoint belongs to
// the requested endpoint family: an exact match, or a "<family>_<variant>" form.
func RelayLogEndpointMatches(stored, filter string) bool {
	return relayLogEndpointMatches(stored, filter)
}

func relayLogEndpointMatches(stored, filter string) bool {
	return stored == filter || strings.HasPrefix(stored, filter+"_")
}

// escapeLogEndpointLike escapes LIKE metacharacters so an endpoint family prefix
// is matched literally (backslash is declared as the ESCAPE char in the query).
func escapeLogEndpointLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
