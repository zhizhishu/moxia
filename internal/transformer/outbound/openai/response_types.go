package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// ResponsesRequest represents the OpenAI Responses API request format.
type ResponsesRequest struct {
	// 字段顺序 = 真 Codex CLI /v1/responses 的顶层键序(2026-10-10 归档的 2 份抓包:
	// 2026-10-10-gpt-6-astra-golden-direct-v1_responses-002.json 与 …-viaoct-…-004.json, 两份完全一致:
	// model, stream, input, tool_choice, parallel_tool_calls, reasoning, store, include,
	// prompt_cache_key, text, client_metadata)。非 Codex 调用方走本字段序; 同协议调用方由 KeyOrder
	// 重放它自己的顺序 —— 所以这里只影响"我们替调用方构造"的那条路。
	// ⚠️ instructions / tools 不在这两份样本里(那两轮没带), 位置**没有原始依据** ⇒ 暂放 input 之后,
	// 标注"位置待真 raw 确认", 不臆造。
	Model                string                `json:"model"`
	Stream               *bool                 `json:"stream,omitempty"`
	Input                ResponsesInput        `json:"input"`
	Instructions         string                `json:"instructions,omitempty"` // 位置待真 raw 确认
	Tools                []ResponsesTool       `json:"tools,omitempty"`        // 位置待真 raw 确认
	ToolsPresent         bool                  `json:"-"`                      // explicit empty tools [] must serialize
	ToolChoice           *ResponsesToolChoice  `json:"tool_choice,omitempty"`
	ParallelToolCalls    *bool                 `json:"parallel_tool_calls,omitempty"`
	Reasoning            *ResponsesReasoning   `json:"reasoning,omitempty"`
	Store                *bool                 `json:"store,omitempty"`
	Include              []string              `json:"include,omitempty"`
	PromptCacheKey       *string               `json:"prompt_cache_key,omitempty"`
	Text                 *ResponsesTextOptions `json:"text,omitempty"`
	ClientMetadata       json.RawMessage       `json:"client_metadata,omitempty"`
	ServiceTier          *string               `json:"service_tier,omitempty"`
	User                 *string               `json:"user,omitempty"`
	PromptCacheRetention *string               `json:"prompt_cache_retention,omitempty"`
	PromptCacheOptions   json.RawMessage       `json:"prompt_cache_options,omitempty"`
	PreviousResponseID   *string               `json:"previous_response_id,omitempty"`
	Metadata             map[string]string     `json:"metadata,omitempty"`
	MaxOutputTokens      *int64                `json:"max_output_tokens,omitempty"`
	Temperature          *float64              `json:"temperature,omitempty"`
	TopP                 *float64              `json:"top_p,omitempty"`
	SafetyIdentifier     *string               `json:"safety_identifier,omitempty"`

	// KeyOrder is the top-level key sequence the Responses client actually sent. It is
	// replayed by MarshalJSON so a same-protocol relay emits the body in the client's
	// member order instead of this struct's field order; an empty value leaves the
	// encoded order alone (non-Codex clients are unaffected).
	KeyOrder []string `json:"-"`
}

// MarshalJSON encodes the request the way the client's own serialiser would: HTML escaping
// off, and the members in the sequence the client used.
func (r ResponsesRequest) MarshalJSON() ([]byte, error) {
	type alias ResponsesRequest
	data, err := encodeJSONNoHTMLEscape(alias(r))
	if err != nil {
		return nil, err
	}
	if r.ToolsPresent && len(r.Tools) == 0 {
		data = injectJSONObjectField(data, "tools", []byte("[]"))
	}
	return reorderTopLevelMembers(data, r.KeyOrder), nil
}

func injectJSONObjectField(data []byte, key string, value []byte) []byte {
	data = bytes.TrimSpace(data)
	if len(data) < 2 || data[0] != '{' || data[len(data)-1] != '}' {
		return data
	}
	field, err := json.Marshal(key)
	if err != nil {
		return data
	}
	out := make([]byte, 0, len(data)+len(field)+len(value)+2)
	out = append(out, data[:len(data)-1]...)
	if len(bytes.TrimSpace(data[1:len(data)-1])) > 0 {
		out = append(out, ',')
	}
	out = append(out, field...)
	out = append(out, ':')
	out = append(out, value...)
	out = append(out, '}')
	return out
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
		return encodeJSONNoHTMLEscape(i.Text)
	}
	return encodeJSONNoHTMLEscape(i.Items)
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

	// input_audio carries audio content for the OpenAI Responses
	// `input_audio` item type: {type:"input_audio", input_audio:{data, format}}.
	InputAudio *ResponsesInputAudio `json:"input_audio,omitempty"`

	// Annotations for output_text content
	Annotations []ResponsesAnnotation `json:"annotations,omitempty"`

	// Function call fields
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Action    string `json:"action,omitempty"`
	// Input carries a custom_tool_call's freeform payload (the item's `input`
	// field), which is used instead of Arguments for Responses custom tools.
	Input string `json:"input,omitempty"`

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
	// uses. Preserved on both the decode (upstream response) and encode (rebuilt
	// input) sides; without it a same-protocol relay drops the field the client
	// echoes back on the following turn.
	Phase *string `json:"phase,omitempty"`
}

// ResponsesInputAudio is the nested payload of an OpenAI Responses
// `input_audio` content item. Data is base64-encoded audio and Format is the
// codec (e.g. "wav", "mp3"), mirroring the internal model.Audio fields.
type ResponsesInputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

// decodeFlexibleJSONString reads a JSON value that is normally a string but may
// arrive as an object/array/number from non-compliant upstreams. Some second-hand
// relay gateways send function-call `arguments` as a raw JSON object instead of a
// stringified JSON. A JSON string is taken verbatim; any other JSON value is
// re-serialized to its compact string form so downstream string handling keeps
// working instead of failing the whole stream event.
func decodeFlexibleJSONString(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", err
		}
		return s, nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return "", err
	}
	return compact.String(), nil
}

// UnmarshalJSON tolerates non-compliant upstreams that send function-call
// `arguments` as a JSON object/array rather than the OpenAI-spec stringified JSON.
func (r *ResponsesItem) UnmarshalJSON(data []byte) error {
	type responsesItemAlias ResponsesItem
	var aux struct {
		responsesItemAlias
		Arguments json.RawMessage `json:"arguments,omitempty"`
		Action    json.RawMessage `json:"action,omitempty"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*r = ResponsesItem(aux.responsesItemAlias)
	r.Raw = compactResponsesRaw(data)
	args, err := decodeFlexibleJSONString(aux.Arguments)
	if err != nil {
		return err
	}
	r.Arguments = args
	action, err := decodeFlexibleJSONString(aux.Action)
	if err != nil {
		return err
	}
	r.Action = action
	if r.Arguments == "" && r.Action != "" {
		r.Arguments = r.Action
	}
	return nil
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

// isResponsesCustomToolCallItemType reports whether an item type is the Responses
// custom_tool_call (freeform-grammar) tool, whose payload lives in `input`.
func isResponsesCustomToolCallItemType(typ string) bool {
	return strings.TrimSpace(typ) == "custom_tool_call"
}

func responsesToolCallName(item *ResponsesItem) string {
	if item == nil {
		return ""
	}
	if name := strings.TrimSpace(item.Name); name != "" {
		return name
	}
	typ := strings.TrimSpace(item.Type)
	switch typ {
	case "function_call":
		return "function"
	case "local_shell_call":
		return "local_shell"
	case "tool_search_call":
		return "tool_search"
	case "custom_tool_call":
		return "custom_tool"
	case "mcp_tool_call":
		return "mcp_tool"
	case "tool_call":
		return "tool"
	default:
		return strings.TrimSuffix(typ, "_call")
	}
}

type ResponsesReasoningSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type ResponsesAnnotation struct {
	Raw        json.RawMessage `json:"-"`
	Type       string          `json:"type"`
	StartIndex *int            `json:"start_index,omitempty"`
	EndIndex   *int            `json:"end_index,omitempty"`
	URL        *string         `json:"url,omitempty"`
	Title      *string         `json:"title,omitempty"`
	FileID     *string         `json:"file_id,omitempty"`
	Filename   *string         `json:"filename,omitempty"`
}

func (a *ResponsesAnnotation) UnmarshalJSON(data []byte) error {
	type alias ResponsesAnnotation
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*a = ResponsesAnnotation(decoded)
	a.Raw = compactResponsesRaw(data)
	return nil
}

func (a ResponsesAnnotation) MarshalJSON() ([]byte, error) {
	if len(a.Raw) != 0 {
		return a.Raw, nil
	}
	type alias ResponsesAnnotation
	return encodeJSONNoHTMLEscape(alias(a))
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

func (t ResponsesTool) MarshalJSON() ([]byte, error) {
	if len(t.Raw) > 0 {
		return t.Raw, nil
	}
	type Alias ResponsesTool
	return encodeJSONNoHTMLEscape(Alias(t))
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

func (t ResponsesToolChoice) MarshalJSON() ([]byte, error) {
	if len(t.Raw) > 0 {
		return t.Raw, nil
	}
	// If only Mode is set and it's a simple mode like "auto", "none", "required"
	if t.Mode != nil && t.Type == nil && t.Name == nil {
		return encodeJSONNoHTMLEscape(*t.Mode)
	}
	// Otherwise, serialize as an object
	type Alias ResponsesToolChoice
	return encodeJSONNoHTMLEscape(Alias(t))
}

type ResponsesTextOptions struct {
	Raw       json.RawMessage      `json:"-"`
	Format    *ResponsesTextFormat `json:"format,omitempty"`
	Verbosity *string              `json:"verbosity,omitempty"`
}

func (t ResponsesTextOptions) MarshalJSON() ([]byte, error) {
	if len(t.Raw) > 0 {
		return t.Raw, nil
	}
	type Alias ResponsesTextOptions
	return encodeJSONNoHTMLEscape(Alias(t))
}

type ResponsesTextFormat struct {
	Type        string          `json:"type,omitempty"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
}
