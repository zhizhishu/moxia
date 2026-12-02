package relay

type imagesUsage struct {
	InputTokens              int                        `json:"input_tokens"`
	OutputTokens             int                        `json:"output_tokens"`
	PromptTokens             int                        `json:"prompt_tokens"`
	CompletionTokens         int                        `json:"completion_tokens"`
	TotalTokens              int                        `json:"total_tokens"`
	PromptTokensDetails      *imagesPromptTokensDetails `json:"prompt_tokens_details,omitempty"`
	CacheCreationInputTokens int                        `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int                        `json:"cache_read_input_tokens,omitempty"`
	InputTokensDetails       *imagesInputTokensDetails  `json:"input_tokens_details,omitempty"`
	OutputTokensDetails      *imagesOutputTokensDetails `json:"output_tokens_details,omitempty"`
	CacheDetails             *imagesGenericCacheDetails `json:"cache_details,omitempty"`
}

type imagesPromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type imagesInputTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type imagesOutputTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

type imagesGenericCacheDetails struct {
	ReadTokens  int `json:"read_tokens"`
	WriteTokens int `json:"write_tokens"`
}

func (u imagesUsage) InputTokenCount() int {
	if u.InputTokens > 0 {
		return u.InputTokens
	}
	return u.PromptTokens
}

func (u imagesUsage) OutputTokenCount() int {
	if u.OutputTokens > 0 {
		return u.OutputTokens
	}
	return u.CompletionTokens
}

func (u imagesUsage) CacheReadTokenCount() int {
	if u.CacheReadInputTokens > 0 {
		return u.CacheReadInputTokens
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens > 0 {
		return u.InputTokensDetails.CachedTokens
	}
	if u.CacheDetails != nil && u.CacheDetails.ReadTokens > 0 {
		return u.CacheDetails.ReadTokens
	}
	return 0
}

func (u imagesUsage) CacheWriteTokenCount() int {
	if u.CacheCreationInputTokens > 0 {
		return u.CacheCreationInputTokens
	}
	if u.CacheDetails != nil && u.CacheDetails.WriteTokens > 0 {
		return u.CacheDetails.WriteTokens
	}
	return 0
}

func (u imagesUsage) HasSeparateCacheInputTokens() bool {
	return u.CacheReadInputTokens > 0 || u.CacheCreationInputTokens > 0
}

func (u imagesUsage) CacheInputTokenCount() int {
	input := u.InputTokenCount()
	cacheTokens := u.CacheReadTokenCount() + u.CacheWriteTokenCount()
	if u.HasSeparateCacheInputTokens() {
		return input + cacheTokens
	}
	if input < cacheTokens {
		return cacheTokens
	}
	return input
}
