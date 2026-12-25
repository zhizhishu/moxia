package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Request types

type ResponsesRequest struct {
	Model                string                `json:"model"`
	Instructions         string                `json:"instructions,omitempty"`
	Input                ResponsesInput        `json:"input"`
	Tools                []ResponsesTool       `json:"tools,omitempty"`
	ToolChoice           *ResponsesToolChoice  `json:"tool_choice,omitempty"`
	ParallelToolCalls    *bool                 `json:"parallel_tool_calls,omitempty"`
	Stream               *bool                 `json:"stream,omitempty"`
	ToolStream           *bool                 `json:"tool_stream,omitempty"`
	Text                 *ResponsesTextOptions `json:"text,omitempty"`
	Store                *bool                 `json:"store,omitempty"`
	ServiceTier          *string               `json:"service_tier,omitempty"`
	User                 *string               `json:"user,omitempty"`
	PromptCacheKey       *string               `json:"prompt_cache_key,omitempty"`
	PromptCacheRetention *string               `json:"prompt_cache_retention,omitempty"`
	PromptCacheOptions   json.RawMessage       `json:"prompt_cache_options,omitempty"`
	PreviousResponseID   *string               `json:"previous_response_id,omitempty"`
	Metadata             map[string]string     `json:"metadata,omitempty"`
	ClientMetadata       json.RawMessage       `json:"client_metadata,omitempty"`
	MaxOutputTokens      *int64                `json:"max_output_tokens,omitempty"`
	Temperature          *float64              `json:"temperature,omitempty"`
	TopP                 *float64              `json:"top_p,omitempty"`
	SafetyIdentifier     *string               `json:"safety_identifier,omitempty"`
	Reasoning            *ResponsesReasoning   `json:"reasoning,omitempty"`
	Include              []string              `json:"include,omitempty"`
	TopLogprobs          *int64                `json:"top_logprobs,omitempty"`
}

type ResponsesInput struct {
	Text  *string
	Items []ResponsesItem
	Raw   json.RawMessage
}

func (i ResponsesInput) MarshalJSON() ([]byte, error) {
	if len(i.Raw) > 0 {
		return i.Raw, nil
	}
	if i.Text != nil {
		return json.Marshal(i.Text)
	}
	return json.Marshal(i.Items)
}

func (i *ResponsesInput) UnmarshalJSON(data []byte) error {
	i.Raw = append(i.Raw[:0], data...)
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		i.Text = &text
		return nil
	}
	var items []ResponsesItem
	if err := json.Unmarshal(data, &items); err == nil {
		i.Items = items
		return nil
	}
	return fmt.Errorf("invalid input format")
}

type ResponsesItem struct {
	Raw      json.RawMessage `json:"-"`
	ID       string          `json:"id,omitempty"`
	Type     string          `json:"type,omitempty"`
	Role     string          `json:"role,omitempty"`
	Content  *ResponsesInput `json:"content,omitempty"`
	Status   *string         `json:"status,omitempty"`
	Text     *string         `json:"text,omitempty"`
	ImageURL *string         `json:"image_url,omitempty"`
	Detail   *string         `json:"detail,omitempty"`

	// input_file fields (Codex / OpenAI Responses document input)
	FileID   *string `json:"file_id,omitempty"`
	Filename *string `json:"filename,omitempty"`
	FileData *string `json:"file_data,omitempty"`
	FileURL  *string `json:"file_url,omitempty"`

	// Annotations for output_text content
	Annotations *[]ResponsesAnnotation `json:"annotations,omitempty"`

	// Function call fields
	CallID string `json:"call_id,omitempty"`
	Name   string `json:"name,omitempty"`
	// Namespace is the Responses function_call/custom_tool_call namespace field.
	// omitempty keeps ordinary function/custom items byte-identical when absent.
	Namespace string `json:"namespace,omitempty"`
	// Arguments is a pointer for the same reason Input is (below): a function_call's
	// in-progress output_item.added event must carry an explicit empty string
	// ("arguments":""), the genuine OpenAI Responses shape — sub2api's passthrough
	// relay confirms real upstream emits it — and omitempty on a bare string would
	// drop it. A nil pointer still omits the field, so message/reasoning items that
	// never set it stay byte-for-byte unchanged. Finalized function_call values are
	// normalized to valid JSON ("{}" when empty) via normalizeToolArguments so a
	// codex client's json.Unmarshal never fails.
	Arguments *string `json:"arguments,omitempty"`
	// Input carries a custom_tool_call's freeform payload. It is a pointer so an
	// explicit empty string ("input":"") can be emitted on the in-progress
	// output_item.added event, matching the genuine upstream shape, while
	// function_call items (nil) omit the field entirely.
	Input *string `json:"input,omitempty"`

	// Function call output
	Output *ResponsesInput `json:"output,omitempty"`

	// Image generation fields
	Result       *string `json:"result,omitempty"`
	Background   *string `json:"background,omitempty"`
	OutputFormat *string `json:"output_format,omitempty"`
	Quality      *string `json:"quality,omitempty"`
	Size         *string `json:"size,omitempty"`

	// Reasoning fields
	Summary          []ResponsesReasoningSummary `json:"summary,omitempty"`
	EncryptedContent *string                     `json:"encrypted_content,omitempty"`

	// Phase carries a Responses message item's `phase` (the codex CLI emits e.g.
	// "commentary" on assistant message items and replays it on the next turn).
	// Kept last so it marshals after content/status, the position the genuine CLI
	// uses. Populated on the upstream->client rebuild.
	Phase *string `json:"phase,omitempty"`
}

// MarshalJSON guarantees a reasoning item always carries a "summary" array, even
// when empty. A codex client allocates the summary container from the
// output_item.added(reasoning) event; if omitempty drops an empty summary, the
// following response.reasoning_summary_part.added / reasoning_summary_text.delta
// reference a summary slot the client never created and it errors ("...
// without active item"). Real OpenAI and the reference relays (CLIProxyAPI) always
// emit "summary":[] on the reasoning item. Other item types are unaffected.
func (item ResponsesItem) MarshalJSON() ([]byte, error) {
	if len(item.Raw) > 0 {
		return item.Raw, nil
	}
	type alias ResponsesItem
	data, err := json.Marshal(alias(item))
	if err != nil {
		return nil, err
	}
	if item.Type != "reasoning" && item.Type != "message" {
		return data, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if item.Type == "reasoning" {
		if _, exists := m["summary"]; !exists {
			m["summary"] = json.RawMessage("[]")
		}
	}
	if item.Type == "message" {
		if _, exists := m["content"]; !exists {
			m["content"] = json.RawMessage("[]")
		}
	}
	return json.Marshal(m)
}

func (item *ResponsesItem) UnmarshalJSON(data []byte) error {
	type alias ResponsesItem
	var aux struct {
		alias
		Output json.RawMessage `json:"output,omitempty"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*item = ResponsesItem(aux.alias)
	if len(aux.Output) == 0 || string(aux.Output) == "null" {
		return nil
	}
	var output ResponsesInput
	if err := json.Unmarshal(aux.Output, &output); err != nil {
		var text string
		if textErr := json.Unmarshal(aux.Output, &text); textErr == nil {
			output.Text = &text
			output.Raw = append(output.Raw[:0], aux.Output...)
		} else {
			return err
		}
	}
	item.Output = &output
	return nil
}

func (item ResponsesItem) isOutputMessageContent() bool {
	if item.Content == nil || len(item.Content.Items) == 0 {
		return false
	}
	for _, ci := range item.Content.Items {
		if ci.Type == "output_text" {
			return true
		}
	}
	return false
}

func isResponsesToolCallItemType(typ string) bool {
	switch strings.TrimSpace(typ) {
	case "tool_call",
		"function_call",
		"local_shell_call",
		"tool_search_call",
		"custom_tool_call",
		"mcp_tool_call":
		return true
	default:
		return false
	}
}

func isResponsesToolOutputItemType(typ string) bool {
	switch strings.TrimSpace(typ) {
	case "function_call_output",
		"tool_search_output",
		"custom_tool_call_output",
		"mcp_tool_call_output":
		return true
	default:
		return false
	}
}

func (item ResponsesItem) GetContentItems() []ResponsesContentItem {
	if item.Content == nil || len(item.Content.Items) == 0 {
		return nil
	}
	result := make([]ResponsesContentItem, 0, len(item.Content.Items))
	for _, ci := range item.Content.Items {
		text := ""
		if ci.Text != nil {
			text = *ci.Text
		}
		result = append(result, ResponsesContentItem{
			Type: ci.Type,
			Text: text,
		})
	}
	return result
}

type ResponsesContentItem struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type ResponsesReasoningSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type ResponsesAnnotation struct {
	Raw json.RawMessage `json:"-"`

	Type       string  `json:"type"`
	StartIndex *int    `json:"start_index,omitempty"`
	EndIndex   *int    `json:"end_index,omitempty"`
	URL        *string `json:"url,omitempty"`
	Title      *string `json:"title,omitempty"`
	FileID     *string `json:"file_id,omitempty"`
	Filename   *string `json:"filename,omitempty"`
}

type ResponsesTool struct {
	Raw               json.RawMessage `json:"-"`
	Type              string          `json:"type,omitempty"`
	Name              string          `json:"name,omitempty"`
	Description       string          `json:"description,omitempty"`
	Parameters        map[string]any  `json:"parameters,omitempty"`
	Strict            *bool           `json:"strict,omitempty"`
	Background        string          `json:"background,omitempty"`
	OutputFormat      string          `json:"output_format,omitempty"`
	Quality           string          `json:"quality,omitempty"`
	Size              string          `json:"size,omitempty"`
	OutputCompression *int64          `json:"output_compression,omitempty"`
	InputFidelity     string          `json:"input_fidelity,omitempty"`
	InputImageMask    map[string]any  `json:"input_image_mask,omitempty"`
	Moderation        string          `json:"moderation,omitempty"`
	PartialImages     *int64          `json:"partial_images,omitempty"`
	Watermark         bool            `json:"watermark,omitempty"`
	Model             string          `json:"model,omitempty"`
	Action            string          `json:"action,omitempty"`
	Complexity        string          `json:"complexity,omitempty"`
	FrameCount        *int64          `json:"frame_count,omitempty"`
	FrameDurationMs   *int64          `json:"frame_duration_ms,omitempty"`
	SVG               json.RawMessage `json:"svg,omitempty"`
}

func (t *ResponsesTool) UnmarshalJSON(data []byte) error {
	type Alias ResponsesTool
	var alias Alias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*t = ResponsesTool(alias)
	t.Raw = append(t.Raw[:0], data...)
	return nil
}

type ResponsesToolChoice struct {
	Raw      json.RawMessage `json:"-"`
	Mode     *string         `json:"mode,omitempty"`
	Type     *string         `json:"type,omitempty"`
	Name     *string         `json:"name,omitempty"`
	Function *struct {
		Name string `json:"name,omitempty"`
	} `json:"function,omitempty"`
}

func (t *ResponsesToolChoice) UnmarshalJSON(data []byte) error {
	raw := append(json.RawMessage(nil), data...)
	var mode string
	if err := json.Unmarshal(data, &mode); err == nil {
		if mode == "" {
			// JSON null (json.Unmarshal leaves the string zero-valued and returns
			// no error) or an explicit empty string is NOT a usable tool_choice
			// mode. Leaving Mode nil lets the outbound omit tool_choice entirely so
			// strict upstreams (e.g. deepseek's serde) don't reject `"tool_choice": ""`.
			t.Raw = raw
			return nil
		}
		t.Mode = &mode
		t.Raw = raw
		return nil
	}

	type Alias ResponsesToolChoice
	var alias Alias
	if err := json.Unmarshal(data, &alias); err == nil {
		*t = ResponsesToolChoice(alias)
		t.Raw = raw
		return nil
	}

	return fmt.Errorf("invalid tool choice format")
}

type ResponsesTextOptions struct {
	Raw       json.RawMessage      `json:"-"`
	Format    *ResponsesTextFormat `json:"format,omitempty"`
	Verbosity *string              `json:"verbosity,omitempty"`
}

func (t *ResponsesTextOptions) UnmarshalJSON(data []byte) error {
	type Alias ResponsesTextOptions
	var alias Alias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*t = ResponsesTextOptions(alias)
	t.Raw = append(t.Raw[:0], data...)
	return nil
}

type ResponsesTextFormat struct {
	Type        string          `json:"type,omitempty"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
}

type ResponsesReasoning struct {
	Effort  string `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Context is the client's reasoning.context. A genuine codex CLI sends "all_turns";
	// capturing it lets the codex shaper leave an explicit client value untouched instead
	// of overwriting it with its own default.
	Context   string `json:"context,omitempty"`
	MaxTokens *int64 `json:"max_tokens,omitempty"`
}

// Response types

type ResponsesResponse struct {
	Object            string          `json:"object"`
	ID                string          `json:"id"`
	Model             string          `json:"model"`
	CreatedAt         int64           `json:"created_at"`
	Output            []ResponsesItem `json:"output"`
	Status            *string         `json:"status,omitempty"`
	ServiceTier       string          `json:"service_tier,omitempty"`
	SystemFingerprint string          `json:"system_fingerprint,omitempty"`
	Usage             *ResponsesUsage `json:"usage,omitempty"`
	Error             *ResponsesError `json:"error,omitempty"`
}

type ResponsesUsage struct {
	InputTokens       int64 `json:"input_tokens"`
	InputTokenDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
		AudioTokens  int64 `json:"audio_tokens,omitempty"`
	} `json:"input_tokens_details"`
	OutputTokens       int64 `json:"output_tokens"`
	OutputTokenDetails struct {
		ReasoningTokens          int64 `json:"reasoning_tokens"`
		AudioTokens              int64 `json:"audio_tokens,omitempty"`
		AcceptedPredictionTokens int64 `json:"accepted_prediction_tokens,omitempty"`
		RejectedPredictionTokens int64 `json:"rejected_prediction_tokens,omitempty"`
	} `json:"output_tokens_details"`
	TotalTokens int64 `json:"total_tokens"`
}

type ResponsesError struct {
	Code    ResponsesErrorCode `json:"code"`
	Message string             `json:"message"`
}

// ResponsesErrorCode accepts both OpenAI string error codes and numeric
// status-like codes from compatible gateways.
type ResponsesErrorCode string

func (c *ResponsesErrorCode) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*c = ""
		return nil
	}

	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*c = ResponsesErrorCode(s)
		return nil
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var n json.Number
	if err := decoder.Decode(&n); err == nil {
		*c = ResponsesErrorCode(n.String())
		return nil
	}

	*c = ResponsesErrorCode(string(data))
	return nil
}

type ResponsesStreamEvent struct {
	Type           string             `json:"type"`
	SequenceNumber int                `json:"sequence_number"`
	Response       *ResponsesResponse `json:"response,omitempty"`
	OutputIndex    *int               `json:"output_index,omitempty"`
	Item           *ResponsesItem     `json:"item,omitempty"`
	ItemID         *string            `json:"item_id,omitempty"`
	ContentIndex   *int               `json:"content_index,omitempty"`
	Delta          string             `json:"delta,omitempty"`
	Text           string             `json:"text,omitempty"`
	Name           string             `json:"name,omitempty"`
	CallID         string             `json:"call_id,omitempty"`
	Arguments      string             `json:"arguments,omitempty"`
	// Input carries the full freeform tool input on a
	// response.custom_tool_call_input.done event.
	Input        string                `json:"input,omitempty"`
	SummaryIndex *int                  `json:"summary_index,omitempty"`
	Part         *ResponsesContentPart `json:"part,omitempty"`

	Annotation      json.RawMessage `json:"annotation,omitempty"`
	AnnotationIndex *int            `json:"annotation_index,omitempty"`
}

type ResponsesContentPart struct {
	Type        string                `json:"type"`
	Text        *string               `json:"text,omitempty"`
	Annotations []ResponsesAnnotation `json:"annotations,omitempty"`
}
