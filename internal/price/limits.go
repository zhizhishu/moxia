package price

import "strings"

// ModelLimit is for the routing display only. Output is not a context limit.
type ModelLimit struct {
	Context int `json:"context"`
	Input   int `json:"input"`
	Output  int `json:"output"`
}

var liveLimits map[string]ModelLimit
var builtinLimits = indexLimits(snapshotLimits)

func collectLimits(raw modelsDevCatalog) map[string]ModelLimit {
	out := make(map[string]ModelLimit)
	for provider, p := range raw {
		for key, m := range p.Models {
			id := strings.TrimSpace(m.ID)
			if id == "" {
				id = strings.TrimSpace(key)
			}
			if id != "" && m.Limit.Context > 0 {
				out[strings.ToLower(provider+"/"+id)] = m.Limit
			}
		}
	}
	return out
}

// Keep complete provider/ID lookups. A short name is safe only if unique.
func indexLimits(qualified map[string]ModelLimit) map[string]ModelLimit {
	out := make(map[string]ModelLimit, len(qualified)*2)
	for key, limit := range qualified {
		out[key] = limit
		short := key[strings.LastIndexByte(key, '/')+1:]
		if _, exists := out[short]; exists {
			out[short] = ModelLimit{}
		} else {
			out[short] = limit
		}
	}
	return out
}

func DisplayLimit(name string) (ModelLimit, string) {
	name = strings.ToLower(strings.TrimSpace(name))
	short := name[strings.LastIndexAny(name, "/:")+1:]
	qualified := strings.Replace(name, ":", "/", 1)
	vendor := vendorForModel(name)
	lookup := func(index map[string]ModelLimit) ModelLimit {
		if limit := index[qualified]; strings.Contains(qualified, "/") && limit.Context > 0 {
			return limit
		}
		if limit := index[vendor+"/"+name]; vendor != "" && limit.Context > 0 {
			return limit
		}
		return index[short]
	}
	llmPriceLock.RLock()
	limit := lookup(liveLimits)
	llmPriceLock.RUnlock()
	if limit.Context > 0 {
		return limit, "models.dev"
	}
	if limit := lookup(builtinLimits); limit.Context > 0 {
		return limit, "snapshot"
	}
	return ModelLimit{}, "estimate"
}
