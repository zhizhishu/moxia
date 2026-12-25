package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// GeminiGenerateContentRequest represents a Gemini API request
// Shared by both inbound and outbound transformers.
type GeminiGenerateContentRequest struct {
	Contents          []*GeminiContent        `json:"contents"`
	SystemInstruction *GeminiContent          `json:"systemInstruction,omitempty"`
	Tools             []*GeminiTool           `json:"tools,omitempty"`
	ToolConfig        *GeminiToolConfig       `json:"toolConfig,omitempty"`
	GenerationConfig  *GeminiGenerationConfig `json:"generationConfig,omitempty"`
	SafetySettings    []*GeminiSafetySetting  `json:"safetySettings,omitempty"`
}

func (r *GeminiGenerateContentRequest) UnmarshalJSON(data []byte) error {
	type alias GeminiGenerateContentRequest
	var parsed alias
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	*r = GeminiGenerateContentRequest(parsed)
	if r.SystemInstruction == nil {
		var legacy struct {
			SystemInstruction *GeminiContent `json:"system_instruction,omitempty"`
		}
		if err := json.Unmarshal(data, &legacy); err != nil {
			return err
		}
		r.SystemInstruction = legacy.SystemInstruction
	}
	return nil
}

// GeminiToolConfig configures tool/function calling behavior.
// See Gemini "toolConfig.functionCallingConfig".
type GeminiToolConfig struct {
	FunctionCallingConfig *GeminiFunctionCallingConfig `json:"functionCallingConfig,omitempty"`
}

// GeminiFunctionCallingConfig controls function calling mode and allowed functions.
type GeminiFunctionCallingConfig struct {
	// Mode is typically one of: AUTO, ANY, NONE.
	Mode string `json:"mode,omitempty"`
	// AllowedFunctionNames restricts which functions can be called when mode is ANY.
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

// GeminiContent represents a message content in Gemini format
type GeminiContent struct {
	Role  string        `json:"role"`
	Parts []*GeminiPart `json:"parts"`
}

// GeminiPart represents a part of content (text, function call, etc.)
type GeminiPart struct {
	Text             string                  `json:"text,omitempty"`
	InlineData       *GeminiBlob             `json:"inlineData,omitempty"`
	FunctionCall     *GeminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *GeminiFunctionResponse `json:"functionResponse,omitempty"`
	FileData         *GeminiFileData         `json:"fileData,omitempty"`
	ImageMetadata    *GeminiImageMetadata    `json:"imageMetadata,omitempty"`
	VideoMetadata    *GeminiVideoMetadata    `json:"videoMetadata,omitempty"`

	// Thought indicates if the part is thought from the model
	Thought bool `json:"thought,omitempty"`

	// ThoughtSignature is an opaque signature for the thought
	ThoughtSignature string `json:"thoughtSignature,omitempty"`
}

// GeminiBlob represents inline binary data
type GeminiImageMetadata struct {
	ReferenceType string `json:"referenceType,omitempty"`
	Role          string `json:"role,omitempty"`
}

type GeminiBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"` // base64 encoded
}

// GeminiFileData represents a reference to a file
type GeminiFileData struct {
	MimeType string `json:"mimeType"`
	FileURI  string `json:"fileUri"`
}

// GeminiVideoMetadata contains video-specific metadata
type GeminiVideoMetadata struct {
	StartOffset string `json:"startOffset,omitempty"`
	EndOffset   string `json:"endOffset,omitempty"`
}

// GeminiFunctionCall represents a function call from the model
type GeminiFunctionCall struct {
	ID   string                 `json:"id,omitempty"`
	Name string                 `json:"name"`
	Args map[string]interface{} `json:"args,omitempty"`
}

// GeminiFunctionResponse represents a function call result
type GeminiFunctionResponse struct {
	ID       string                 `json:"id,omitempty"`
	Name     string                 `json:"name"`
	Response map[string]interface{} `json:"response"`
}

// GeminiTool represents a tool/function definition
type GeminiTool struct {
	GoogleSearch         json.RawMessage              `json:"googleSearch,omitempty"`
	FunctionDeclarations []*GeminiFunctionDeclaration `json:"functionDeclarations,omitempty"`
	CodeExecution        *GeminiCodeExecution         `json:"codeExecution,omitempty"`
}

// GeminiFunctionDeclaration describes a function that can be called
type GeminiFunctionDeclaration struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
}

// GeminiCodeExecution represents code execution capability
type GeminiCodeExecution struct{}

// GeminiGenerationConfig controls generation parameters
type GeminiGenerationConfig struct {
	Temperature        *float64           `json:"temperature,omitempty"`
	TopP               *float64           `json:"topP,omitempty"`
	TopK               *int               `json:"topK,omitempty"`
	CandidateCount     int                `json:"candidateCount,omitempty"`
	MaxOutputTokens    int                `json:"maxOutputTokens,omitempty"`
	StopSequences      []string           `json:"stopSequences,omitempty"`
	ResponseMimeType   string             `json:"responseMimeType,omitempty"`
	ResponseSchema     *GeminiSchema      `json:"responseSchema,omitempty"`
	ResponseModalities []string           `json:"responseModalities,omitempty"`
	ImageConfig        *GeminiImageConfig `json:"imageConfig,omitempty"`

	// ThinkingConfig is the thinking features configuration
	ThinkingConfig *GeminiThinkingConfig `json:"thinkingConfig,omitempty"`
}

// GeminiImageConfig carries Gemini/OpenRouter-style image generation options.
type GeminiImageOutputOptions struct {
	MimeType           string `json:"mimeType,omitempty"`
	CompressionQuality *int   `json:"compressionQuality,omitempty"`
}

type GeminiImageConfig struct {
	Background         string                    `json:"background,omitempty"`
	Task               string                    `json:"task,omitempty"`
	ImageOutputOptions *GeminiImageOutputOptions `json:"imageOutputOptions,omitempty"`
	PersonGeneration   string                    `json:"personGeneration,omitempty"`
	ProminentPeople    string                    `json:"prominentPeople,omitempty"`
	AspectRatio        string                    `json:"aspectRatio,omitempty"`
	ImageSize          string                    `json:"imageSize,omitempty"`
}

// GeminiSchema for structured output
type GeminiSchema struct {
	Type       string                   `json:"type"`
	Properties map[string]*GeminiSchema `json:"properties,omitempty"`
	Items      *GeminiSchema            `json:"items,omitempty"`
	Required   []string                 `json:"required,omitempty"`
	Enum       []string                 `json:"enum,omitempty"`
}

// GeminiThinkingConfig is the thinking features configuration
type GeminiThinkingConfig struct {
	// IncludeThoughts indicates whether to include thoughts in the response
	IncludeThoughts        bool `json:"includeThoughts,omitempty"`
	IncludeThoughtsPresent bool `json:"-"`

	// ThinkingBudget is the thinking budget in tokens
	ThinkingBudget *int32 `json:"thinkingBudget,omitempty"`

	// ThinkingLevel is the level of thoughts tokens that the model should generate
	ThinkingLevel string `json:"thinkingLevel,omitempty"`
}

// GeminiSafetySetting configures content safety filtering
type GeminiSafetySetting struct {
	Category  string `json:"category"`
	Threshold string `json:"threshold"`
}

// GeminiGenerateContentResponse represents a Gemini API response
type GeminiGenerateContentResponse struct {
	Candidates     []*GeminiCandidate    `json:"candidates,omitempty"`
	PromptFeedback *GeminiPromptFeedback `json:"promptFeedback,omitempty"`
	UsageMetadata  *GeminiUsageMetadata  `json:"usageMetadata,omitempty"`
	ModelVersion   string                `json:"modelVersion,omitempty"`
}

// GeminiCandidate represents a generated response candidate
type GeminiCandidate struct {
	Content       *GeminiContent        `json:"content,omitempty"`
	FinishReason  *string               `json:"finishReason,omitempty"`
	Index         int                   `json:"index"`
	SafetyRatings []*GeminiSafetyRating `json:"safetyRatings,omitempty"`
}

// GeminiSafetyRating represents content safety evaluation
type GeminiSafetyRating struct {
	Category    string `json:"category"`
	Probability string `json:"probability"`
	Blocked     bool   `json:"blocked,omitempty"`
}

// GeminiPromptFeedback provides feedback on the prompt
type GeminiPromptFeedback struct {
	BlockReason   string                `json:"blockReason,omitempty"`
	SafetyRatings []*GeminiSafetyRating `json:"safetyRatings,omitempty"`
}

// GeminiUsageMetadata provides token usage information
type GeminiModalityCount struct {
	Modality   string `json:"modality"`
	TokenCount int    `json:"tokenCount"`
}

type GeminiUsageMetadata struct {
	PromptTokensDetails     []GeminiModalityCount `json:"promptTokensDetails,omitempty"`
	CandidatesTokensDetails []GeminiModalityCount `json:"candidatesTokensDetails,omitempty"`
	CacheTokensDetails      []GeminiModalityCount `json:"cacheTokensDetails,omitempty"`
	PromptTokenCount        int                   `json:"promptTokenCount"`
	CandidatesTokenCount    int                   `json:"candidatesTokenCount,omitempty"`
	TotalTokenCount         int                   `json:"totalTokenCount"`

	// CachedContentTokenCount is the number of tokens in the cached content
	CachedContentTokenCount int `json:"cachedContentTokenCount,omitempty"`

	// ThoughtsTokenCount is the number of tokens in the model's thoughts
	ThoughtsTokenCount             int  `json:"thoughtsTokenCount,omitempty"`
	ThoughtsTokenCountPresent      bool `json:"-"`
	CandidateCountReported         bool `json:"-"`
	PromptTokenCountPresent        bool `json:"-"`
	CachedContentTokenCountPresent bool `json:"-"`
}

func (u *GeminiUsageMetadata) UnmarshalJSON(data []byte) error {
	type alias GeminiUsageMetadata
	var wire struct {
		alias
		Thoughts      *int `json:"thoughtsTokenCount"`
		Candidates    *int `json:"candidatesTokenCount"`
		Prompt        *int `json:"promptTokenCount"`
		CachedContent *int `json:"cachedContentTokenCount"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*u = GeminiUsageMetadata(wire.alias)
	if wire.Prompt != nil {
		u.PromptTokenCount = *wire.Prompt
		u.PromptTokenCountPresent = true
	}
	if wire.CachedContent != nil {
		u.CachedContentTokenCount = *wire.CachedContent
		u.CachedContentTokenCountPresent = true
	}
	if wire.Candidates != nil {
		u.CandidatesTokenCount = *wire.Candidates
		u.CandidateCountReported = *wire.Candidates == 0
	}
	if wire.Thoughts != nil {
		u.ThoughtsTokenCount = *wire.Thoughts
		u.ThoughtsTokenCountPresent = true
	}
	return nil
}

func (u *GeminiUsageMetadata) HasThoughtsTokenCount() bool {
	return u != nil && (u.ThoughtsTokenCountPresent || u.ThoughtsTokenCount > 0)
}

func (c *GeminiThinkingConfig) UnmarshalJSON(b []byte) error {
	type alias GeminiThinkingConfig
	var v struct {
		alias
		Explicit *bool `json:"includeThoughts"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*c = GeminiThinkingConfig(v.alias)
	if v.Explicit != nil {
		c.IncludeThoughts, c.IncludeThoughtsPresent = *v.Explicit, true
	}
	return nil
}
func (c GeminiThinkingConfig) MarshalJSON() ([]byte, error) {
	type alias GeminiThinkingConfig
	if !c.IncludeThoughtsPresent {
		return json.Marshal(alias(c))
	}
	return json.Marshal(struct {
		alias
		Explicit bool `json:"includeThoughts"`
	}{alias(c), c.IncludeThoughts})
}

// geminiMediaAnnotation has no user text or media bytes. Indexing all media,
// including documents, avoids shifting MASK onto an unrelated attachment.
type geminiMediaAnnotation struct {
	MIME      string
	Image     *GeminiImageMetadata
	Signature string
	Thought   bool
}

// Capture only native metadata, never raw text or attachments: shaped and redacted
// content remains the source of truth during the outbound rebuild.
func (r *GeminiGenerateContentRequest) CaptureImageControls(meta map[string]string) {
	if cfg := r.GenerationConfig; cfg != nil && cfg.ImageConfig != nil {
		b, _ := json.Marshal(cfg.ImageConfig)
		meta["gemini_native_image_config"] = string(b)
	}
	for i, c := range r.Contents {
		if c == nil {
			continue
		}
		var m []geminiMediaAnnotation
		found := false
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			var mime string
			switch {
			case p.InlineData != nil:
				mime = p.InlineData.MimeType
			case p.FileData != nil:
				mime = p.FileData.MimeType
			default:
				continue
			}
			m = append(m, geminiMediaAnnotation{mime, p.ImageMetadata, p.ThoughtSignature, p.Thought})
			found = found || p.ImageMetadata != nil || p.ThoughtSignature != "" || p.Thought || p.FileData != nil && mime != ""
		}
		if found {
			b, _ := json.Marshal(m)
			meta[fmt.Sprintf("gemini_image_parts_%d", i)] = string(b)
		}
	}
	var search []json.RawMessage
	for _, t := range r.Tools {
		if t != nil && len(t.GoogleSearch) > 0 {
			search = append(search, t.GoogleSearch)
		}
	}
	if len(search) > 0 {
		b, _ := json.Marshal(search)
		meta["gemini_google_search"] = string(b)
	}
}
func (p *GeminiPart) isImage() bool {
	return p.InlineData != nil && strings.HasPrefix(strings.ToLower(p.InlineData.MimeType), "image/") || p.FileData != nil && strings.HasPrefix(strings.ToLower(p.FileData.MimeType), "image/")
}
func (c *GeminiContent) RestoreImageMetadata(meta map[string]string, index *int) {
	if index == nil {
		return
	}
	var info []geminiMediaAnnotation
	raw := meta[fmt.Sprintf("gemini_image_parts_%d", *index)]
	if raw == "" || json.Unmarshal([]byte(raw), &info) != nil {
		return
	}
	j := 0
	for _, p := range c.Parts {
		if p.InlineData == nil && p.FileData == nil {
			continue
		}
		if j >= len(info) {
			break
		}
		a := info[j]
		j++
		if p.FileData != nil && a.MIME != "" {
			p.FileData.MimeType = a.MIME
		}
		p.ImageMetadata, p.ThoughtSignature, p.Thought = a.Image, a.Signature, a.Thought
	}
}
func GeminiModalityDetails(native []GeminiModalityCount) []ModalityTokenCount {
	var out []ModalityTokenCount
	for _, v := range native {
		out = append(out, ModalityTokenCount{Modality: v.Modality, TokenCount: int64(v.TokenCount)})
	}
	return out
}
func NativeGeminiModalityDetails(in []ModalityTokenCount) (out, cache []GeminiModalityCount) {
	for _, v := range in {
		if v.Modality == "CACHED_IMAGE" {
			cache = append(cache, GeminiModalityCount{"IMAGE", int(v.TokenCount)})
		} else {
			out = append(out, GeminiModalityCount{v.Modality, int(v.TokenCount)})
		}
	}
	return
}
