package anthropic

import "encoding/json"

// UnmarshalJSON keeps explicit zero values distinguishable from absent fields.
// The Anthropic streaming wire sends message_start usage once and then
// cumulative message_delta usage; a delta field that is present (even 0) must
// overwrite the prior value, while an omitted field inherits it.
func (u *Usage) UnmarshalJSON(data []byte) error {
	type alias Usage
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*u = Usage(a)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	decodeInt := func(key string, present *bool, target *int64) {
		v, ok := raw[key]
		if !ok {
			return
		}
		trimmed := string(v)
		if trimmed == "" || trimmed == "null" {
			*target = 0
			return
		}
		*present = true
		var n int64
		if err := json.Unmarshal(v, &n); err == nil {
			*target = n
		}
	}
	decodeInt("input_tokens", &u.InputTokensPresent, &u.InputTokens)
	decodeInt("output_tokens", &u.OutputTokensPresent, &u.OutputTokens)
	decodeInt("cache_creation_input_tokens", &u.CacheCreationInputTokensPresent, &u.CacheCreationInputTokens)
	decodeInt("cache_read_input_tokens", &u.CacheReadInputTokensPresent, &u.CacheReadInputTokens)

	u.OutputZeroReported = u.OutputTokensPresent && u.OutputTokens == 0

	if nestedRaw, ok := raw["cache_creation"]; ok {
		trimmed := string(nestedRaw)
		if trimmed != "" && trimmed != "null" {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(nestedRaw, &nested); err == nil {
				u.CacheCreation = &CacheCreationUsage{}
				if v, ok := nested["ephemeral_5m_input_tokens"]; ok {
					u.CacheCreation5mPresent = true
					var n int64
					if json.Unmarshal(v, &n) == nil {
						u.CacheCreation5mInputTokens = n
						u.CacheCreation.Ephemeral5mInputTokens = n
					}
				}
				if v, ok := nested["ephemeral_1h_input_tokens"]; ok {
					u.CacheCreation1hPresent = true
					var n int64
					if json.Unmarshal(v, &n) == nil {
						u.CacheCreation1hInputTokens = n
						u.CacheCreation.Ephemeral1hInputTokens = n
					}
				}
				if !u.CacheCreationInputTokensPresent {
					u.CacheCreationInputTokens = u.CacheCreation5mInputTokens + u.CacheCreation1hInputTokens
					u.CacheCreationInputTokensPresent = true
					u.CacheCreationInputTokensDerived = true
				}
			}
		}
	}
	return nil
}

// MergeMessagesUsage merges a cumulative Messages usage delta over prev:
//   - a field present in delta overwrites prev even when explicitly 0;
//   - an absent field inherits prev;
//   - output tokens are cumulative, so a present delta value replaces prev;
//   - the nested cache_creation 5m/1h split is stored as a breakdown and the
//     effective write total is never the split added on top of the flat total;
//   - TotalTokens is recomputed as input + output + cache_read + cache_write.
func MergeMessagesUsage(prev, delta *Usage) *Usage {
	return mergeMessagesUsage(prev, delta)
}

func mergeMessagesUsage(prev, delta *Usage) *Usage {
	if prev == nil {
		return normalizeMessagesUsage(cloneMessagesUsage(delta))
	}
	if delta == nil {
		return normalizeMessagesUsage(cloneMessagesUsage(prev))
	}
	merged := *prev
	// Deep-copy nested pointers so callers never alias shared state.
	if prev.CacheCreation != nil {
		cc := *prev.CacheCreation
		merged.CacheCreation = &cc
	}

	if delta.InputTokensPresent {
		merged.InputTokens = delta.InputTokens
		merged.InputTokensPresent = true
	}
	if delta.OutputTokensPresent {
		merged.OutputTokens = delta.OutputTokens
		merged.OutputTokensPresent = true
		merged.OutputZeroReported = delta.OutputTokens == 0
	}
	if delta.CacheReadInputTokensPresent {
		merged.CacheReadInputTokens = delta.CacheReadInputTokens
		merged.CacheReadInputTokensPresent = true
	}

	// Cache-write total: an explicit flat total always wins. If only the nested
	// TTL split arrived, derive the total from that split. A total derived from
	// an earlier split stays derived so later TTL-only updates may recompute it;
	// an explicitly reported flat total (including 0) locks the total. Never add
	// the split to a flat total.
	deltaFlatExplicit := delta.CacheCreationInputTokensPresent && !delta.CacheCreationInputTokensDerived
	if deltaFlatExplicit {
		merged.CacheCreationInputTokens = delta.CacheCreationInputTokens
		merged.CacheCreationInputTokensPresent = true
		merged.CacheCreationInputTokensDerived = false
	}
	if delta.CacheCreation5mPresent || delta.CacheCreation1hPresent {
		if merged.CacheCreation == nil {
			merged.CacheCreation = &CacheCreationUsage{}
		}
		if delta.CacheCreation5mPresent {
			merged.CacheCreation5mInputTokens = delta.CacheCreation5mInputTokens
			merged.CacheCreation5mPresent = true
			merged.CacheCreation.Ephemeral5mInputTokens = delta.CacheCreation5mInputTokens
		}
		if delta.CacheCreation1hPresent {
			merged.CacheCreation1hInputTokens = delta.CacheCreation1hInputTokens
			merged.CacheCreation1hPresent = true
			merged.CacheCreation.Ephemeral1hInputTokens = delta.CacheCreation1hInputTokens
		}
		if !merged.CacheCreationInputTokensPresent || merged.CacheCreationInputTokensDerived {
			merged.CacheCreationInputTokens = merged.CacheCreation5mInputTokens + merged.CacheCreation1hInputTokens
			merged.CacheCreationInputTokensPresent = true
			merged.CacheCreationInputTokensDerived = true
		}
	}
	if deltaFlatExplicit && delta.CacheCreationInputTokens == 0 &&
		!delta.CacheCreation5mPresent && !delta.CacheCreation1hPresent {
		// An explicit zero flat total supersedes any stale TTL breakdown carried
		// over from an earlier frame; it must not be re-derived from old buckets.
		merged.CacheCreation5mInputTokens = 0
		merged.CacheCreation1hInputTokens = 0
		merged.CacheCreation5mPresent = false
		merged.CacheCreation1hPresent = false
		merged.CacheCreation = nil
		merged.CacheCreationInputTokensDerived = false
	}

	if delta.ServiceTier != "" {
		merged.ServiceTier = delta.ServiceTier
	}

	writeTotal := merged.CacheCreationInputTokens
	if !merged.CacheCreationInputTokensPresent && writeTotal == 0 {
		writeTotal = merged.CacheCreation5mInputTokens + merged.CacheCreation1hInputTokens
	}
	merged.TotalTokens = merged.InputTokens + merged.OutputTokens +
		merged.CacheReadInputTokens + writeTotal
	return &merged
}

func cloneMessagesUsage(u *Usage) *Usage {
	if u == nil {
		return nil
	}
	clone := *u
	if u.CacheCreation != nil {
		cc := *u.CacheCreation
		clone.CacheCreation = &cc
	}
	return &clone
}

func normalizeMessagesUsage(u *Usage) *Usage {
	if u == nil {
		return nil
	}
	if !u.CacheCreationInputTokensPresent && u.CacheCreationInputTokens == 0 &&
		(u.CacheCreation5mInputTokens > 0 || u.CacheCreation1hInputTokens > 0) {
		u.CacheCreationInputTokens = u.CacheCreation5mInputTokens + u.CacheCreation1hInputTokens
		u.CacheCreationInputTokensPresent = true
		u.CacheCreationInputTokensDerived = true
	}
	u.TotalTokens = u.InputTokens + u.OutputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	return u
}
