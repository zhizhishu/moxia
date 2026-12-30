package model

import (
	"bytes"
	"encoding/json"
)

// OpenAICacheWrite is the upstream's nested write report, not a billing input.
// A nil count was not reported. The two lifetimes need not cover the total.
type OpenAICacheWrite struct {
	Tokens       *int64
	TTL30mTokens *int64
	TTL12hTokens *int64
}

// ParseOpenAICacheWrite reads just the usage object, shared by Responses and Chat.
// Do not infer a bucket from retention, a model name, or another bucket.
func ParseOpenAICacheWrite(data []byte) *OpenAICacheWrite {
	if !bytes.Contains(data, []byte(`"cache_write_tokens`)) && !bytes.Contains(data, []byte(`"cache_creation_tokens"`)) {
		return nil
	}
	type details struct {
		Write    json.RawMessage `json:"cache_write_tokens"`
		Creation json.RawMessage `json:"cache_creation_tokens"`
		Buckets  json.RawMessage `json:"cache_write_tokens_details"`
	}
	var usage struct {
		Input  details `json:"input_tokens_details"`
		Prompt details `json:"prompt_tokens_details"`
	}
	if json.Unmarshal(data, &usage) != nil {
		return nil
	}
	// Choose one breakdown, never splice two aliases into a synthetic split.
	raw := usage.Input.Buckets
	if raw == nil {
		raw = usage.Prompt.Buckets
	}
	var buckets struct {
		Short json.RawMessage `json:"ttl_30m_tokens"`
		Long  json.RawMessage `json:"ttl_12h_tokens"`
	}
	if raw != nil && json.Unmarshal(raw, &buckets) != nil {
		buckets.Short, buckets.Long = nil, nil
	}
	// Bad optional counters must not break an otherwise valid model response.
	count := func(fields ...json.RawMessage) *int64 {
		for _, field := range fields {
			var n *int64
			if field != nil && json.Unmarshal(field, &n) == nil && n != nil && *n >= 0 {
				return n
			}
		}
		return nil
	}
	write := OpenAICacheWrite{
		Tokens:       count(usage.Input.Write, usage.Input.Creation, usage.Prompt.Write, usage.Prompt.Creation),
		TTL30mTokens: count(buckets.Short),
		TTL12hTokens: count(buckets.Long),
	}
	if write.Tokens == nil && write.TTL30mTokens == nil && write.TTL12hTokens == nil {
		return nil
	}
	return &write
}
