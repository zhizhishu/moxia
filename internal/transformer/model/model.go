package model

import (
	"encoding/json"
	"net/url"
)

type APIFormat string

const (
	APIFormatOpenAIChatCompletion  APIFormat = "openai/chat_completions"
	APIFormatOpenAIResponse        APIFormat = "openai/responses"
	APIFormatOpenAIImageGeneration APIFormat = "openai/image_generation"
	APIFormatOpenAIEmbedding       APIFormat = "openai/embeddings"
	APIFormatGeminiContents        APIFormat = "gemini/contents"
	APIFormatAnthropicMessage      APIFormat = "anthropic/messages"
	APIFormatAiSDKText             APIFormat = "aisdk/text"
	APIFormatAiSDKDataStream       APIFormat = "aisdk/datastream"
)

// Request is the unified llm request model for AxonHub, to keep compatibility with major app and framework.
// It choose to base on the OpenAI chat completion request, but add some extra fields to support more features.
type InternalLLMRequest struct {
	// RawInboundBodyBytes 是入站原始请求体的字节数（feat/rpm-tpm）：渠道 TPM 闸门的
	// 本地估算输入按 len/4 口径从它折算（估算口径见 balancer/channel_gate.go 头注释）。
	// 只在 parseRequest 填充，不进任何出站序列化。
	RawInboundBodyBytes int `json:"-"`
	// PromptOverridesApplied marks that request-level prompt rules changed this
	// request's messages/instructions for the current attempt. It is runtime
	// bookkeeping only and never serialized.
	PromptOverridesApplied bool `json:"-"`

	// Messages is a list of messages to send to the llm model.
	// For chat completion requests, this field is required.
	// For embedding requests, this field should be empty and Input should be used instead.
	Messages []Message `json:"messages,omitempty" validator:"required,min=1"`

	// Embedding API 参数（与 Messages 互斥）
	// EmbeddingInput is the text or texts to get embeddings for.
	// For embedding requests, this field is required.
	// For chat completion requests, this field should be empty.
	EmbeddingInput *EmbeddingInput `json:"embedding_input,omitempty"` // string or string[]
	// EmbeddingDimensions is the number of dimensions for the embedding output.
	// Only supported for certain embedding models.
	EmbeddingDimensions *int64 `json:"embedding_dimensions,omitempty"`
	// EmbeddingEncodingFormat is the format of the embedding output.
	// Can be "float" or "base64". Defaults to "float".
	EmbeddingEncodingFormat *string `json:"embedding_encoding_format,omitempty"`

	// Model is the model ID used to generate the response.
	Model string `json:"model" validator:"required"`

	// Number between -2.0 and 2.0. Positive values penalize new tokens based on
	// their existing frequency in the text so far, decreasing the model's likelihood
	// to repeat the same line verbatim.
	//
	// See [OpenAI's
	// documentation](https://platform.openai.com/docs/api-reference/parameter-details)
	// for more information.
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`

	// Whether to return log probabilities of the output tokens or not. If true,
	// returns the log probabilities of each output token returned in the `content` of
	// `message`.
	Logprobs *bool `json:"logprobs,omitempty"`

	// An upper bound for the number of tokens that can be generated for a completion,
	// including visible output tokens and
	// [reasoning tokens](https://platform.openai.com/docs/guides/reasoning).
	MaxCompletionTokens *int64 `json:"max_completion_tokens,omitempty"`

	// The maximum number of [tokens](/tokenizer) that can be generated in the chat
	// completion. This value can be used to control
	// [costs](https://openai.com/api/pricing/) for text generated via API.
	//
	// This value is now deprecated in favor of `max_completion_tokens`, and is not
	// compatible with
	// [o-series models](https://platform.openai.com/docs/guides/reasoning).
	MaxTokens *int64 `json:"max_tokens,omitempty"`

	// How many chat completion choices / images to generate. Billing is usage-token based
	// (buildBillingSnapshot), so cost scales with the upstream usage returned for all
	// choices/images — no separate n multiplier needed. Forwarded to chat and threaded
	// into the /v1/images/generations bridge payload; mirrors new-api, which carries a
	// general top-level n.
	N *int64 `json:"n,omitempty"`

	// Number between -2.0 and 2.0. Positive values penalize new tokens based on
	// whether they appear in the text so far, increasing the model's likelihood to
	// talk about new topics.
	PresencePenalty *float64 `json:"presence_penalty,omitempty"`

	// This feature is in Beta. If specified, our system will make a best effort to
	// sample deterministically, such that repeated requests with the same `seed` and
	// parameters should return the same result. Determinism is not guaranteed, and you
	// should refer to the `system_fingerprint` response parameter to monitor changes
	// in the backend.
	Seed *int64 `json:"seed,omitempty"`

	// Whether or not to store the output of this chat completion request for use in
	// our [model distillation](https://platform.openai.com/docs/guides/distillation)
	// or [evals](https://platform.openai.com/docs/guides/evals) products.
	//
	// Supports text and image inputs. Note: image inputs over 10MB will be dropped.
	Store *bool `json:"store,omitzero"`

	// What sampling temperature to use, between 0 and 2. Higher values like 0.8 will
	// make the output more random, while lower values like 0.2 will make it more
	// focused and deterministic. We generally recommend altering this or `top_p` but
	// not both.
	Temperature *float64 `json:"temperature,omitempty"`

	// An integer between 0 and 20 specifying the number of most likely tokens to
	// return at each token position, each with an associated log probability.
	// `logprobs` must be set to `true` if this parameter is used.
	TopLogprobs *int64 `json:"top_logprobs,omitzero"`

	// An alternative to sampling with temperature, called nucleus sampling, where the
	// model considers the results of the tokens with top_p probability mass. So 0.1
	// means only the tokens comprising the top 10% probability mass are considered.
	//
	// We generally recommend altering this or `temperature` but not both.
	TopP *float64 `json:"top_p,omitempty"`

	// Nucleus sampling limit: only sample from the top K options for each subsequent
	// token. Used by Anthropic Messages. Not supported by OpenAI Chat/Responses.
	TopK *int64 `json:"top_k,omitempty"`

	// Used by OpenAI to cache responses for similar requests to optimize your cache
	// hit rates. Replaces the `user` field.
	// [Learn more](https://platform.openai.com/docs/guides/prompt-caching).
	PromptCacheKey *string `json:"prompt_cache_key,omitempty"`

	// The retention policy for the prompt cache. Supported by OpenAI Chat
	// Completions and Responses. Valid values are provider-defined.
	PromptCacheRetention *string `json:"prompt_cache_retention,omitempty"`
	// Newer OpenAI cache controls (e.g. GPT-6.2 ttl). Preserve opaque shape
	// across Chat and Responses without interpreting provider-specific options.
	PromptCacheOptions json.RawMessage `json:"prompt_cache_options,omitempty"`

	// PreviousResponseID is the OpenAI Responses conversation cursor. It must only
	// be forwarded to Responses upstreams that can own that response id.
	PreviousResponseID *string `json:"previous_response_id,omitempty"`

	// A stable identifier used to help detect users of your application that may be
	// violating OpenAI's usage policies. The IDs should be a string that uniquely
	// identifies each user. We recommend hashing their username or email address, in
	// order to avoid sending us any identifying information.
	// [Learn more](https://platform.openai.com/docs/guides/safety-best-practices#safety-identifiers).
	SafetyIdentifier *string `json:"safety_identifier,omitzero"`

	// This field is being replaced by `safety_identifier` and `prompt_cache_key`. Use
	// `prompt_cache_key` instead to maintain caching optimizations. A stable
	// identifier for your end-users. Used to boost cache hit rates by better bucketing
	// similar requests and to help OpenAI detect and prevent abuse.
	// [Learn more](https://platform.openai.com/docs/guides/safety-best-practices#safety-identifiers).
	User *string `json:"user,omitempty"`

	// Parameters for audio output. Required when audio output is requested with
	// `modalities: ["audio"]`.
	// [Learn more](https://platform.openai.com/docs/guides/audio).
	// TODO
	// Audio ChatCompletionAudioParam `json:"audio,omitzero"`

	// Modify the likelihood of specified tokens appearing in the completion.
	//
	// Accepts a JSON object that maps tokens (specified by their token ID in the
	// tokenizer) to an associated bias value from -100 to 100. Mathematically, the
	// bias is added to the logits generated by the model prior to sampling. The exact
	// effect will vary per model, but values between -1 and 1 should decrease or
	// increase likelihood of selection; values like -100 or 100 should result in a ban
	// or exclusive selection of the relevant token.
	LogitBias map[string]int64 `json:"logit_bias,omitempty"`

	// Set of 16 key-value pairs that can be attached to an object. This can be useful
	// for storing additional information about the object in a structured format, and
	// querying for objects via API or the dashboard.
	//
	// Keys are strings with a maximum length of 64 characters. Values are strings with
	// a maximum length of 512 characters.
	Metadata map[string]string `json:"metadata,omitempty"`

	// Output types that you would like the model to generate. Most models are capable
	// of generating text, which is the default:
	//
	// `["text"]`
	// To generate audio, you can use:
	// `["text", "audio"]`
	// To generate image, you can use:
	// `["text", "image"]`
	// Please note that not all models support audio and image generation.
	// Any of "text", "audio", "image".
	Modalities []string `json:"modalities,omitempty"`

	Audio *struct {
		Format string `json:"format,omitempty"`
		Voice  string `json:"voice,omitempty"`
	} `json:"audio,omitempty"`

	// Controls effort on reasoning for reasoning models. It can be set to "low", "medium", or "high".
	ReasoningEffort string `json:"reasoning_effort,omitempty"`

	// ReasoningSummary carries the client's reasoning.summary preference (e.g. "auto",
	// "concise", "detailed"). A genuine codex CLI always sends reasoning.summary="auto"
	// alongside the effort; that field is what makes a Responses upstream emit
	// response.reasoning_summary_text.delta events *during* a long reasoning turn. Without
	// it the upstream reasons silently and a long max-effort turn streams nothing to the
	// client until the final message (perceived as a hang). Help field: only the Responses
	// outbound projects it back onto reasoning.summary; other outbounds ignore it.
	ReasoningSummary string `json:"-"`

	// ReasoningContext carries the client's reasoning.context preference. The upstream
	// requires context="all_turns" on any request bearing the header
	// X-OpenAI-Internal-Codex-Responses-Lite: true, which oct synthesizes for every codex
	// outbound — so the codex shaper (ensureCodexReasoningContext) fills this in when the
	// client left it empty, keeping header and body consistent. An explicit client value is
	// never overwritten. Help field: only the Responses outbound projects it back onto
	// reasoning.context; other outbounds ignore it.
	ReasoningContext string `json:"-"`

	// Reasoning budget for reasoning models.
	// Help fields， will not be sent to the llm service.
	ReasoningBudget *int64 `json:"-"`

	// AdaptiveThinking indicates the client requested adaptive thinking mode.
	// Help field, will not be sent to the llm service.
	AdaptiveThinking bool `json:"-"`

	// EnableThinking is used by Alibaba Qwen models to enable thinking/reasoning output.
	EnableThinking *bool `json:"enable_thinking,omitempty"`

	// ThinkingBudget is the Qwen / DashScope thinking token budget, sent
	// alongside EnableThinking. It is a TOP-LEVEL field on that platform — it
	// does NOT live inside chat_template_kwargs.
	//
	// Only emitted for Qwen-family models: new-api found that sending it to any
	// other upstream is an immediate 400, so it strips it by model family
	// (relaykit/dto/openai_request.go:139-141).
	ThinkingBudget *int64 `json:"thinking_budget,omitempty"`

	// Thinking is used by DeepSeek to control thinking mode.
	// e.g., {"type": "disabled"} or {"type": "enabled", "budget_tokens": 1024}
	Thinking json.RawMessage `json:"thinking,omitempty"`

	// ChatTemplateKwargs is used by Nvidia to pass chat template kwargs.
	// e.g., {"enable_thinking": true}
	ChatTemplateKwargs json.RawMessage `json:"chat_template_kwargs,omitempty"`

	// Specifies the processing type used for serving the request.
	ServiceTier *string `json:"service_tier,omitempty"`

	// Not supported with latest reasoning models `o3` and `o4-mini`.
	//
	// Up to 4 sequences where the API will stop generating further tokens. The
	// returned text will not contain the stop sequence.
	Stop *Stop `json:"stop,omitempty"` // string or []string

	Stream        *bool          `json:"stream,omitempty"`
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`
	// ToolStream enables provider-side streaming of function-call arguments.
	// GLM 4.6+ requires this separate switch in addition to stream=true.
	ToolStream *bool `json:"tool_stream,omitempty"`

	// Static predicted output content, such as the content of a text file that is
	// being regenerated.
	// TODO
	// Prediction ChatCompletionPredictionContentParam `json:"prediction,omitempty"`

	// Whether to enable
	// [parallel function calling](https://platform.openai.com/docs/guides/function-calling#configuring-parallel-function-calling)
	// during tool use.
	ParallelToolCalls *bool  `json:"parallel_tool_calls,omitempty"`
	Tools             []Tool `json:"tools,omitempty"`
	// ToolsPresent records that the inbound request carried a top-level tools
	// field even when it was an explicit empty array. Presence must survive
	// conversion so explicit `tools: []` is never replaced by default tools.
	ToolsPresent bool        `json:"-"`
	ToolChoice   *ToolChoice `json:"tool_choice,omitempty"`

	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`

	// Help fields， will not be sent to the llm service.

	// ExtraBody is helpful to extend the request for different providers.
	// It will not be sent to the OpenAI server.
	ExtraBody json.RawMessage `json:"extra_body,omitempty"`

	// RawRequest is the raw request from the client.
	RawRequest []byte `json:"-"`

	// RawAPIFormat is the original format of the request.
	// e.g. the request from the chat/completions endpoint is in the openai/chat_completion format.
	RawAPIFormat APIFormat `json:"-"`

	// TransformerMetadata stores transformer-specific metadata for preserving format during transformations.
	// This is a help field and will not be sent to the llm service.
	TransformerMetadata map[string]string `json:"-"`

	// TransformOptions stores transformer-specific options for preserving request format.
	// This is a help field and will not be sent to the llm service.
	TransformOptions TransformOptions `json:"-"`

	// Include specifies additional output data to include in the model response.
	// This is a help field and will not be sent to the llm service.
	// e.g., "file_search_call.results", "message.input_image.image_url", "reasoning.encrypted_content"
	Include []string `json:"-"`

	// ClientMetadata preserves OpenAI Responses client_metadata. Codex clients use
	// it for installation/window/turn identity, so same-protocol Responses relays
	// must not drop it.
	ClientMetadata json.RawMessage `json:"-"`

	// AnthropicContextManagement preserves Claude Code's native
	// context_management object. Claude Code uses it for long conversations and
	// automatic compaction; dropping it makes relayed requests diverge from the
	// real client shape even when the endpoint/model are correct.
	AnthropicContextManagement json.RawMessage `json:"-"`

	// AnthropicThinking preserves the native Anthropic thinking object for
	// same-protocol Claude/Claude Code relays. In particular, Claude Code sends
	// {"type":"disabled"} for its structured title request; treating the missing
	// internal reasoning effort as "please synthesize adaptive thinking" mutates
	// the request shape and can make upstream routers choose the wrong path.
	AnthropicThinking json.RawMessage `json:"-"`

	// AnthropicOutputConfig preserves Claude Code's native output_config object,
	// including structured-output format schemas used by the title request.
	AnthropicOutputConfig json.RawMessage `json:"-"`

	// AnthropicToolsPresent records that the inbound Anthropic request contained
	// a tools field even when it was an empty array. Claude Code includes
	// "tools":[] in no-tool turns, and some routers key client-shape detection on
	// that exact presence rather than only on semantic content.
	AnthropicToolsPresent bool `json:"-"`

	// AnthropicExtraTopLevel preserves the inbound Claude request's top-level keys
	// that the transformer does not model (for example the client's `safeguards`
	// object). A same-protocol Claude -> Claude relay must hand the provider back
	// the request the CLI actually sent; dropping an unrecognised key changes the
	// request shape and can drop a control the provider honours.
	AnthropicExtraTopLevel map[string]json.RawMessage `json:"-"`

	// AnthropicKeyOrder preserves the inbound Claude request's top-level key sequence.
	// A same-protocol Claude -> Claude relay emits its body with the client's member
	// order: identical members in a different order are a different byte sequence, and
	// the request shape a CLI presents is part of what a strict upstream fingerprints.
	AnthropicKeyOrder []string `json:"-"`

	// ResponsesRawRequestFields preserve same-protocol OpenAI Responses request
	// shapes that cannot be represented losslessly by the chat-like internal model.
	ResponsesInstructions  *string           `json:"-"`
	ResponsesInputRaw      json.RawMessage   `json:"-"`
	ResponsesToolsRaw      []json.RawMessage `json:"-"`
	ResponsesToolChoiceRaw json.RawMessage   `json:"-"`
	ResponsesTextRaw       json.RawMessage   `json:"-"`

	// ResponsesCompactionTriggerOnly marks a Responses request whose input is
	// exactly one legal compaction_trigger item and nothing else. It is a narrow
	// capability marker: callers must not fabricate a user message for it, and
	// empty-input validation and the Codex pure-trigger shape keep this contract.
	ResponsesCompactionTriggerOnly bool `json:"-"`

	// Includes mixed history + trigger; only the narrow flag above permits empty input.
	ResponsesCompactionTrigger bool `json:"-"`

	// ResponsesToolsPresent records that the inbound Responses request contained
	// a top-level tools field even when it was an explicit empty array. Presence
	// must survive clone/serialization and suppress default/history tool restore.
	ResponsesToolsPresent bool `json:"-"`

	// ResponsesKeyOrder preserves the inbound Responses request's top-level key sequence.
	// A same-protocol codex relay emits its body with the client's member order: the same
	// members in a different order are a different byte sequence on the wire.
	ResponsesKeyOrder []string `json:"-"`

	// Query stores the original query parameters from the inbound request.
	// This is a help field and will not be sent to the llm service.
	Query url.Values `json:"-"`
}
