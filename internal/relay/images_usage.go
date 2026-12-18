package relay

// ImagesUsage names the existing relay wire shape for protocol adapters.
type ImagesUsage = imagesUsage

type imagesUsage struct {
	InputTextTokens          int                        `json:"input_text_tokens,omitempty"`
	InputImageTokens         int                        `json:"input_image_tokens,omitempty"`
	OutputTextTokens         int                        `json:"output_text_tokens,omitempty"`
	OutputImageTokens        int                        `json:"output_image_tokens,omitempty"`
	ThinkingTokens           int                        `json:"thinking_tokens,omitempty"`
	CachedImageTokens        int                        `json:"cached_image_tokens,omitempty"`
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

type imagesPromptTokensDetails = imagesInputTokensDetails

type imagesInputTokensDetails struct {
	TextTokens          int                   `json:"text_tokens,omitempty"`
	ImageTokens         int                   `json:"image_tokens,omitempty"`
	CachedTokens        int                   `json:"cached_tokens"`
	CachedTokensDetails *imagesModalityCounts `json:"cached_tokens_details,omitempty"`
}

type imagesModalityCounts struct {
	ImageTokens *int `json:"image_tokens,omitempty"`
	TextTokens  *int `json:"text_tokens,omitempty"`
}

type imagesOutputTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
	TextTokens      int `json:"text_tokens,omitempty"`
	ImageTokens     int `json:"image_tokens,omitempty"`
}

type imagesGenericCacheDetails struct {
	ReadTokens  int `json:"read_tokens"`
	WriteTokens int `json:"write_tokens"`
}

func (u imagesUsage) InputTokenCount() int {
	if u.InputTokens > 0 {
		return u.InputTokens
	}
	if u.PromptTokens > 0 {
		return u.PromptTokens
	}
	s := u.modalities()
	return int(s.inputImage + s.inputText)
}

func (u imagesUsage) OutputTokenCount() int {
	if u.OutputTokens > 0 {
		return u.OutputTokens
	}
	if u.CompletionTokens > 0 {
		return u.CompletionTokens
	}
	s := u.modalities()
	return int(s.outputImage + s.outputText)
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
	for _, d := range []*imagesInputTokensDetails{u.InputTokensDetails, u.PromptTokensDetails} {
		if d != nil && d.CachedTokensDetails != nil {
			c := d.CachedTokensDetails
			var count int
			if c.ImageTokens != nil {
				count += max(0, *c.ImageTokens)
			}
			if c.TextTokens != nil {
				count += max(0, *c.TextTokens)
			}
			if count > 0 {
				return count
			}
		}
	}
	return max(0, u.CachedImageTokens)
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

type imageModalities struct {
	inputText, inputImage, cachedImage int64
	outputText, outputImage            int64 // outputText includes separately reported thinking
	cacheSplitKnown                    bool
}

func (u imagesUsage) modalities() imageModalities {
	s := imageModalities{
		inputText: int64(max(0, u.InputTextTokens)), inputImage: int64(max(0, u.InputImageTokens)),
		outputText: int64(max(0, u.OutputTextTokens)), outputImage: int64(max(0, u.OutputImageTokens)),
		cachedImage: int64(max(0, u.CachedImageTokens)), cacheSplitKnown: u.CachedImageTokens > 0,
	}
	for _, d := range []*imagesInputTokensDetails{u.InputTokensDetails, u.PromptTokensDetails} {
		if d == nil {
			continue
		}
		if s.inputImage == 0 {
			s.inputImage = int64(max(0, d.ImageTokens))
		}
		if s.inputText == 0 {
			s.inputText = int64(max(0, d.TextTokens))
		}
		if c := d.CachedTokensDetails; !s.cacheSplitKnown && c != nil && c.ImageTokens != nil {
			s.cachedImage = int64(max(0, *c.ImageTokens))
			s.cacheSplitKnown = true
		}
	}
	if d := u.OutputTokensDetails; d != nil {
		if s.outputImage == 0 {
			s.outputImage = int64(max(0, d.ImageTokens))
		}
		if s.outputText == 0 {
			s.outputText = int64(max(0, d.TextTokens))
		}
	}
	// Native thinking is parallel to output text; the wire output aggregate,
	// when present, already contains both. Do not add nested inclusive reasoning.
	s.outputText += int64(max(0, u.ThinkingTokens))
	return s
}
