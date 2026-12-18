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
	// A refresh publishes a new index; all candidates should see the same one.
	llmPriceLock.RLock()
	live := liveLimits
	llmPriceLock.RUnlock()
	return resolveDisplayLimit(strings.ToLower(strings.TrimSpace(name)), live, builtinLimits)
}

func resolveDisplayLimit(name string, live, builtin map[string]ModelLimit) (ModelLimit, string) {
	lookup := func(id string) (ModelLimit, string) {
		short := id[strings.LastIndexAny(id, "/:")+1:]
		qualified := strings.Replace(id, ":", "/", 1)
		vendor := vendorForModel(id)
		find := func(index map[string]ModelLimit) ModelLimit {
			if limit := index[qualified]; strings.Contains(qualified, "/") && limit.Context > 0 {
				return limit
			}
			if limit := index[vendor+"/"+id]; vendor != "" && limit.Context > 0 {
				return limit
			}
			limit, exists := index[short]
			if exists && limit.Context == 0 && short != "" && short != id {
				v := vendorForModel(short)
				if canonical := index[v+"/"+short]; v != "" && canonical.Context > 0 {
					return canonical
				}
			}
			return limit
		}
		if limit := find(live); limit.Context > 0 {
			return limit, "models.dev"
		}
		return find(builtin), "snapshot"
	}
	if limit, source := lookup(name); limit.Context > 0 {
		return limit, source
	}

	// Strip only trailing effort modifiers, never part of the provider or model family.
	base := name
	for {
		i := strings.LastIndexAny(base, "-:")
		if i < 0 {
			break
		}
		switch base[i:] {
		case "-xhigh", "-high", "-medium", "-low", "-max", "-minimal", "-none", "-thinking", ":thinking":
			base = base[:i]
			continue
		}
		break
	}
	if base != name {
		if limit, source := lookup(base); limit.Context > 0 {
			return limit, source
		}
	}

	// Swap the version separator only (5.5 <-> 5-5), not a provider or family separator.
	if alternate := alternateVersionSeparator(base); alternate != "" {
		if limit, source := lookup(alternate); limit.Context > 0 {
			return limit, source
		}
	}
	return ModelLimit{}, "estimate"
}

func alternateVersionSeparator(base string) string {
	for i := strings.LastIndexAny(base, "/:") + 2; i+1 < len(base); i++ {
		if (base[i] != '.' && base[i] != '-') ||
			base[i-1] < '0' || base[i-1] > '9' || base[i+1] < '0' || base[i+1] > '9' {
			continue
		}
		separator := "-"
		if base[i] == '-' {
			separator = "."
		}
		return base[:i] + separator + base[i+1:]
	}
	return ""
}
