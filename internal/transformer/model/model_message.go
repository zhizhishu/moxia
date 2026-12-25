package model

import (
	"encoding/json"
	"errors"
)

type TransformOptions struct {
	// ArrayInputs specifies whether the original input was an array.
	ArrayInputs *bool `json:"-"`

	// AnthropicAutoCacheControl enables conservative automatic cache_control
	// injection for stable Anthropic prompt prefixes.
	AnthropicAutoCacheControl bool `json:"-"`

	// ClaudeContextManagementInjected records that context_management was filled by the
	// relay (relay_claude_cli_shape_keys), not sent by the client. The Anthropic outbound
	// drops an injected one when the final thinking is not enabled/adaptive, because
	// clear_thinking_20251015 is rejected with 400 otherwise. A client's own value is never
	// touched.
	ClaudeContextManagementInjected bool `json:"-"`

	// ClaudeNonCLICaller is set by the relay (per attempt) when the downstream caller is
	// positively known NOT to be a Claude Code CLI (no claude-cli/ User-Agent, no claude-code
	// beta). Only then may the Anthropic outbound rewrite a native raw thinking object the
	// target model rejects ({"type":"enabled","budget_tokens":N} on an adaptive-only model).
	// Zero value = do not touch: model tests, unknown callers and genuine CLI callers keep
	// their thinking byte-identical, so a missed assignment can never alter a CLI body.
	ClaudeNonCLICaller bool `json:"-"`

	// AnthropicOneMillionBeta records that the client requested a Claude 1M
	// compatibility alias such as opus[1m]. Routing can later replace Model with
	// the provider's real model id, so the beta flag must not depend only on the
	// current Model string.
	AnthropicOneMillionBeta bool `json:"-"`

	// FromAnthropicInbound records that this request entered the relay through the native
	// Anthropic (/v1/messages) inbound, i.e. the caller itself speaks the same protocol the
	// Anthropic outbound emits. The outbound uses it to leave the caller's message boundaries
	// alone: merging adjacent same-role messages exists for CROSS-protocol traffic (OpenAI-format
	// consecutive tool messages each becoming their own user message), and applying it to a
	// same-protocol caller rewrites its bytes (measured: direct leg 2 messages, via oct 1).
	FromAnthropicInbound bool `json:"-"`

	// AnthropicBetas preserves client-supplied Anthropic beta names that arrived
	// in request bodies. Some proxy-compatible clients put betas in JSON instead
	// of the Anthropic-Beta header; outbound Anthropic requests merge these into
	// the header instead of forwarding a non-standard body field.
	AnthropicBetas []string `json:"-"`

	// AnthropicVersion is the actual Anthropic-Version the caller asked for
	// (header, or body anthropic_version for Bedrock-style requests). Empty means
	// the legacy 2023-06-01 contract. Outbound resolves the Messages contract
	// from this value and never downgrades it to bypass a newer contract.
	AnthropicVersion string `json:"-"`

	// SuppressClaudeIdentity, when true, tells the Anthropic outbound transformer
	// NOT to synthesize the Claude CLI billing-header / agent-identity system
	// blocks. The relay sets this when a channel's cloak mode is "never" — e.g. a
	// domestic GLM/DeepSeek Anthropic-compatible upstream that must not receive
	// injected Claude identity. Default false preserves the cloak behaviour, so
	// auto/always channels (and non-relay callers) keep the genuine-CLI shape that
	// the relay requires. A genuine client's own system blocks always pass through.
	SuppressClaudeIdentity bool `json:"-"`

	// ThinkingToContent (channel opt-in) always folds reasoning_content into
	// message.content as <think>…</think> on the chat inbound wire (stream and
	// non-stream; tool-call turns skipped). Mirrors new-api's
	// thinking_to_content for clients that only render content. Default false:
	// existing channels and non-chat inbounds are unchanged. Application-layer only
	// (client-facing body); never touches outbound TLS/headers.
	ThinkingToContent bool `json:"-"`

	// VerbatimUpstreamURL tells an outbound adapter that baseUrl is already the
	// final request URL. Custom chat (type 6) sets it so embeddings are not
	// rejoined onto /v1/embeddings. Never serialized.
	VerbatimUpstreamURL bool `json:"-"`
}

type StreamOptions struct {
	// If set, an additional chunk will be streamed before the data: [DONE] message.
	// The usage field on this chunk shows the token usage statistics for the entire request,
	// and the choices field will always be an empty array.
	// All other chunks will also include a usage field, but with a null value.
	IncludeUsage bool `json:"include_usage,omitempty"`
}

type Stop struct {
	Stop         *string
	MultipleStop []string
}

func (s Stop) MarshalJSON() ([]byte, error) {
	if s.Stop != nil {
		return json.Marshal(s.Stop)
	}

	if len(s.MultipleStop) > 0 {
		return json.Marshal(s.MultipleStop)
	}

	return []byte("[]"), nil
}

func (s *Stop) UnmarshalJSON(data []byte) error {
	var str string

	err := json.Unmarshal(data, &str)
	if err == nil {
		s.Stop = &str
		return nil
	}

	var strs []string

	err = json.Unmarshal(data, &strs)
	if err == nil {
		s.MultipleStop = strs
		return nil
	}

	return errors.New("invalid stop type")
}

// ResponsesWebSearchEvent carries search progress or an added/done output
// item between the OpenAI Responses adapters, never on the Chat wire.
type ResponsesWebSearchEvent struct {
	Type        string          `json:"-"` // output_item.added/done or response.web_search_call.*
	ItemID      string          `json:"-"`
	OutputIndex int             `json:"-"`
	ItemRaw     json.RawMessage `json:"-"` // raw web_search_call JSON for added/done
}

// ResponsesCompactionEvent carries an opaque Responses compaction output item
// (V2 remote compaction) across the internal model without translating it.
type ResponsesCompactionEvent struct {
	Type        string `json:"-"` // output_item.added/done
	OutputIndex int    `json:"-"`
	// OutputIndexPresent distinguishes a real output_index:0 from an omitted
	// field. Missing index must never be treated as slot 0.
	OutputIndexPresent bool            `json:"-"`
	ItemRaw            json.RawMessage `json:"-"` // raw compaction item JSON
	// SourceSlot is the outbound adapter's stable one-to-one lifecycle key for
	// this upstream item (idx:N / id:X / anon:N). Downstream slot allocation maps
	// from this key, never by content equality or by reusing the upstream index.
	SourceSlot string `json:"-"`
}

// ResponsesCompactionSlot carries the original output_index identity of one
// opaque compaction item through streaming aggregation. HasOutputIndex mirrors
// the upstream event presence so an absent index is not confused with slot 0.
type ResponsesCompactionSlot struct {
	OutputIndex    int             `json:"-"`
	HasOutputIndex bool            `json:"-"`
	ItemRaw        json.RawMessage `json:"-"`
	SourceSlot     string          `json:"-"`
}

// ResponsesOutputSlot preserves one upstream Responses non-stream output item's
// position (and for message items its text segment) across the internal model.
// Same-protocol non-stream relays rebuild output from these slots so
// [message, compaction, message] keeps its real order and messages split around
// opaque compaction items instead of being flattened and re-appended at the end.
type ResponsesOutputSlot struct {
	Kind        string            `json:"-"` // reasoning, message, web_search, tool_call, image, compaction
	Index       int               `json:"-"` // tool_call index or image output index
	Text        string            `json:"-"` // message/reasoning text segment
	Signature   string            `json:"-"` // tagged reasoning signature
	ItemID      *string           `json:"-"`
	Phase       *string           `json:"-"`
	Annotations []json.RawMessage `json:"-"`
	Raw         json.RawMessage   `json:"-"` // opaque web_search/compaction item JSON
}

// Message represents a message in the conversation.
type Message struct {
	// Native result items include incomplete calls without a base64 result.
	ResponsesImageItems []ResponsesImageData `json:"-"`
	Role                string               `json:"role,omitempty"`
	// Content of the message.
	// string or []ContentPart, be careful about the omitzero tag, it required.
	// Some framework may depended on the behavior, we should not response the field if not present.
	Content MessageContent `json:"content,omitzero"`
	Name    *string        `json:"name,omitempty"`

	// The refusal message generated by the model.
	Refusal string `json:"refusal,omitempty"`

	// For tool call response.
	// Deprecated OpenAI Chat function_call field. Inbound transformers normalize it
	// into ToolCalls so the rest of the relay can use one tool-call representation.
	FunctionCall *FunctionCall `json:"function_call,omitempty"`

	// The index of the message that the tool call is associated with.
	// Is is a help field, will not be sent to the llm service.
	MessageIndex *int    `json:"-"`
	ToolCallID   *string `json:"tool_call_id,omitempty"`
	// The name of the tool call.
	// Is is a help field, will not be sent to the llm service.
	ToolCallName *string `json:"-"`
	// This field is a help field, will not be sent to the llm service.
	ToolCallIsError *bool      `json:"-"`
	ToolCalls       []ToolCall `json:"tool_calls,omitempty"`

	// Images is used by some providers (e.g., Gemini via OpenAI compat) for image generation responses.
	// Images will be merged into Content.MultipleContent during response processing.
	Images []MessageContentPart `json:"images,omitempty"`

	Audio *struct {
		Data       string `json:"data,omitempty"`
		ExpiresAt  int64  `json:"expires_at,omitempty"`
		ID         string `json:"id,omitempty"`
		Transcript string `json:"transcript,omitempty"`
	} `json:"audio,omitempty"`

	// This property is used for the "reasoning" feature supported by deepseek-reasoner
	// the doc from deepseek:
	// - https://api-docs.deepseek.com/api/create-chat-completion#responses
	ReasoningContent *string `json:"reasoning_content,omitempty"`

	// Reasoning is used by some providers (e.g., OpenRouter, Ollama cloud) as an alternative to ReasoningContent.
	// Both fields serve the same purpose, use GetReasoningContent() to get the value.
	Reasoning *string `json:"reasoning,omitempty"`

	// Help field, will not be sent to the llm service, to adapt the anthropic think signature.
	ReasoningSignature *string `json:"reasoning_signature,omitempty"`

	// ResponsesPhase carries an OpenAI Responses message item's `phase` field
	// (the codex CLI emits e.g. "commentary" on an assistant message item and
	// replays it on the next turn). It is a help field: the chat / gemini /
	// anthropic outbounds never serialize it, only the Responses outbound parse
	// and inbound rebuild re-emit it verbatim, so a same-protocol Responses
	// relay preserves the client's replayed phase. "phase" is not part of the
	// internal model's wire contract, hence json:"-".
	ResponsesPhase *string `json:"-"`

	// ResponsesItemID carries an OpenAI Responses message item's own `id` (e.g.
	// "msg_0e71a8f0...") parsed off the upstream response. It is a help field
	// mirroring ResponsesPhase: only the Responses outbound parse sets it and the
	// Responses inbound rebuild re-emits it verbatim, so oct hands the client the
	// upstream's own id instead of minting a short one. The client replays that id
	// on the next turn, and the upstream then sees the id format it minted. Empty
	// when the upstream sent no id, in which case the inbound mints a msg_ fallback.
	// Not part of the internal model's wire contract, hence json:"-".
	ResponsesItemID *string `json:"-"`

	// ResponsesAnnotations carries output_text annotations, including url_citation.
	ResponsesAnnotations []json.RawMessage `json:"-"`

	// ResponsesWebSearchItems preserves complete web_search_call items with action and results.
	ResponsesWebSearchItems []json.RawMessage `json:"-"`

	// ResponsesWebSearchEvents carries the streaming lifecycle for those items.
	ResponsesWebSearchEvents []ResponsesWebSearchEvent `json:"-"`

	// ResponsesCompactionItems preserves opaque V2 compaction output items.
	ResponsesCompactionItems []json.RawMessage `json:"-"`

	// ResponsesCompactionItemSlots carries the output_index identity for each
	// ResponsesCompactionItems entry so aggregation can dedup by slot while
	// keeping identical content on different slots as separate items.
	ResponsesCompactionItemSlots []ResponsesCompactionSlot `json:"-"`

	// ResponsesCompactionEvents carries their streaming lifecycle.
	ResponsesCompactionEvents []ResponsesCompactionEvent `json:"-"`

	// ResponsesOutputSlots preserves non-stream upstream Responses output item
	// order (including message segments split around compaction items).
	ResponsesOutputSlots []ResponsesOutputSlot `json:"-"`

	// CacheControl is used for provider-specific cache control (e.g., Anthropic).
	// This field is not serialized in JSON.
	CacheControl *CacheControl `json:"-"`

	// AnthropicMessageOutputConfig is a help field carrying the per-message
	// output_config an anthropic client attached to this message (claude CLI
	// 2.1.28x per-turn effort on mid-conversation system messages). Not
	// serialized; the anthropic outbound re-emits it verbatim.
	AnthropicMessageOutputConfig json.RawMessage `json:"-"`
}

func (m *Message) ClearHelpFields() {
	m.ReasoningContent = nil
	m.Reasoning = nil
	m.ReasoningSignature = nil
}

// GetReasoningContent returns the reasoning content from either ReasoningContent or Reasoning field.
// Different providers use different field names for the same purpose.
func (m *Message) GetReasoningContent() string {
	if m.ReasoningContent != nil {
		return *m.ReasoningContent
	}
	if m.Reasoning != nil {
		return *m.Reasoning
	}
	return ""
}

// SetReasoningContent sets the reasoning content to the ReasoningContent field.
func (m *Message) SetReasoningContent(s string) {
	m.ReasoningContent = &s
}

type MessageContent struct {
	Content         *string              `json:"content,omitempty"`
	MultipleContent []MessageContentPart `json:"multiple_content,omitempty"`
}

func (c MessageContent) MarshalJSON() ([]byte, error) {
	if len(c.MultipleContent) > 0 {
		if len(c.MultipleContent) == 1 && c.MultipleContent[0].Type == "text" {
			return json.Marshal(c.MultipleContent[0].Text)
		}

		return json.Marshal(c.MultipleContent)
	}

	return json.Marshal(c.Content)
}

func (c *MessageContent) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}

	var str string

	err := json.Unmarshal(data, &str)
	if err == nil {
		c.Content = &str
		return nil
	}

	var parts []MessageContentPart

	err = json.Unmarshal(data, &parts)
	if err == nil {
		c.MultipleContent = parts
		return nil
	}

	return errors.New("invalid content type")
}

// MessageContentPart represents different types of content (text, image, etc.)
// ResponsesImageData is request-local metadata for a native Responses image item
// or progress frame. It is never serialized on other protocols.
type ResponsesImageData struct {
	Index int
	Event string
	Raw   json.RawMessage
}

type MessageContentPart struct {
	ResponsesImage *ResponsesImageData `json:"-"`
	// Type is the type of the content part.
	// e.g. "text", "image_url"
	Type string `json:"type"`
	// Text is the text content, required when type is "text"
	Text *string `json:"text,omitempty"`

	// ImageURL is the image URL content, required when type is "image_url"
	ImageURL *ImageURL `json:"image_url,omitempty"`

	// Audio is the audio content, required when type is "input_audio"
	Audio *Audio `json:"input_audio,omitempty"`

	// File is the file content, required when type is "file"
	File *File `json:"file,omitempty"`

	// CacheControl is used for provider-specific cache control (e.g., Anthropic).
	// This field is not serialized in JSON.
	CacheControl *CacheControl `json:"-"`
}

// ImageURL represents an image URL with optional detail level.
type ImageURL struct {
	// URL is the URL of the image.
	URL string `json:"url"`

	// Specifies the detail level of the image. Learn more in the
	// [Vision guide](https://platform.openai.com/docs/guides/vision#low-or-high-fidelity-image-understanding).
	//
	// Any of "auto", "low", "high".
	Detail *string `json:"detail,omitempty"`
}

type Audio struct {
	// The format of the encoded audio data. Currently supports "wav" and "mp3".
	//
	// Any of "wav", "mp3".
	Format string `json:"format"`

	// Base64 encoded audio data.
	Data string `json:"data"`
}

type File struct {
	// The filename of the file.
	Filename string `json:"filename"`
	// The base64 encoded data of the file.
	// For OpenAI Chat this is a data URL (e.g. "data:application/pdf;base64,...").
	// Document carriers (Anthropic document / Codex Responses input_file) also
	// store base64 documents here as a data URL so a single field round-trips
	// across providers.
	FileData string `json:"file_data"`

	// MediaType is the document MIME type (e.g. "application/pdf"). It is set when
	// the source carried an explicit media type that is not already encoded in
	// FileData's data URL. Not part of the OpenAI Chat schema, so it is omitted
	// when empty to avoid changing existing passthrough output.
	MediaType string `json:"media_type,omitempty"`

	// FileURL holds a remote document URL when the source referenced the document
	// by URL instead of inline base64 data.
	FileURL string `json:"file_url,omitempty"`

	// FileID holds a provider-side file identifier (e.g. Anthropic Files API or
	// OpenAI uploaded file id) when the source referenced the document by id.
	FileID string `json:"file_id,omitempty"`
}

// ResponseFormat specifies the format of the response.
type ResponseFormat struct {
	// Any of "json_schema", "json_object", "text".
	Type string `json:"type"`
	// TODO: Schema
	JSONSchema json.RawMessage `json:"json_schema,omitempty"`
}
