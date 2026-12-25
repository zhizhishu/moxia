package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

// applyGPT62ResponsesCompat updates only the genuine OpenAI Responses wire
// dialect. Third-party Responses proxies and other model generations retain
// their existing request shapes and CLI-specific fields.
func applyGPT62ResponsesCompat(req *ResponsesRequest, baseURL string) {
	if req == nil || !isGPT62ReasoningModel(req.Model) || !isOpenAIOfficialChatBase(baseURL) {
		return
	}
	req.Temperature = nil
	req.TopP = nil
	if req.Reasoning != nil {
		effort := model.CanonicalEffort(req.Reasoning.Effort)
		if effort == "none" || effort == "minimal" {
			req.Reasoning.Effort = "low"
		}
	}
	if len(req.Include) > 0 {
		filtered := make([]string, 0, len(req.Include))
		for _, value := range req.Include {
			if value != "message.output_text.logprobs" {
				filtered = append(filtered, value)
			}
		}
		req.Include = filtered
	}
	if req.PromptCacheRetention != nil {
		if len(req.PromptCacheOptions) == 0 {
			req.PromptCacheOptions = json.RawMessage(`{"ttl":"30m"}`)
		}
		req.PromptCacheRetention = nil
	}
}

// ResponseOutbound implements the Outbound interface for OpenAI Responses API.
type ResponseOutbound struct {
	// Stream state tracking
	streamID    string
	streamModel string
	initialized bool

	toolCallSlotByOutputIndex        map[int]int
	toolCallIDByOutputIndex          map[int]string
	toolCallNameByOutputIndex        map[int]string
	toolCallNameEmittedByOutputIndex map[int]bool
	toolCallNamespaceByOutputIndex   map[int]string
	toolCallArgsByOutputIndex        map[int]string
	// Streaming item identity -> streaming output_index. Terminal snapshots can
	// prepend/omit non-streamed items, so their array position is not an identity.
	toolCallOutputIndexByItemID map[string]int
	toolCallOutputIndexByCallID map[string]int
	maxStreamingOutputIndex     int
	hasStreamingOutputIndex     bool
	// toolCallIsCustomByOutputIndex marks an output index whose tool call is a
	// Responses custom_tool_call (freeform-grammar tool). Its payload arrives as
	// `input` (via custom_tool_call_input.delta/.done and the item's `input`
	// field) instead of `arguments`, and it must be re-emitted downstream as a
	// custom_tool_call, so we carry the marker through model.ToolCall.Type.
	toolCallIsCustomByOutputIndex map[int]bool
	hasToolCallStream             bool
	hasTextStream                 bool
	hasReasoningStream            bool
	hasReasoningSignatureStream   bool
	hasAnnotationsStream          bool
	hasWebSearchStream            bool
	webSearchDone                 map[string]bool
	compactionDone                map[string]bool
	compactionAnnounced           map[string]bool
	compactionDoneSlots           map[int]bool
	compactionDoneKeys            map[string]bool
	compactionSourceByID          map[string]string
	compactionAnonSeq             int
	compactionPendingAnon         map[string][]string
	compactionDoneAnonRaw         map[string]int
	compactionOpenAnon            map[string][]string
	streamedTextByOutputIndex     map[int]string
	streamedTextByItemID          map[string]string
	streamedTextUnkeyed           string
	imageItemsDone                map[string]bool
	skipResponseMetadata          bool
	upstreamTerminalSeen          bool
}

// UpstreamTerminalObserved reports whether this adapter observed a real
// upstream terminal event (response.completed/done/incomplete/failed, [DONE], or
// a complete non-stream response). Compatibility timers synthesize a client
// completion without any of these and must not promote turn-state/history.
func (o *ResponseOutbound) UpstreamTerminalObserved() bool {
	return o != nil && o.upstreamTerminalSeen
}

func (o *ResponseOutbound) TransformRequest(ctx context.Context, request *model.InternalLLMRequest, baseUrl, key string) (*http.Request, error) {
	if request == nil {
		return nil, fmt.Errorf("request is nil")
	}

	// A metadata-only chunk would become an extra empty SSE frame for Chat.
	// Keep direct (zero-value) and native Responses parsing enabled.
	o.skipResponseMetadata = request.RawAPIFormat != "" && request.RawAPIFormat != model.APIFormatOpenAIResponse

	// Convert to Responses API request format
	responsesReq := ConvertToResponsesRequest(request)
	applyGPT62ResponsesCompat(responsesReq, baseUrl)
	applyMetaMuseResponsesCompat(responsesReq, request.RawAPIFormat, baseUrl)

	// encodeJSONNoHTMLEscape, not json.Marshal: a captured genuine Codex CLI body keeps
	// <, > and & raw, and the encoder is what makes them raw again on the way out.
	body, err := encodeJSONNoHTMLEscape(responsesReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal responses api request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if responsesReq.Stream != nil && *responsesReq.Stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	// The genuine Codex CLI (Rust/reqwest) sends NO Accept-Encoding header at all, so
	// octopus deliberately sets none here — a byte-for-byte match with real codex. Both
	// upstream transports (stock net/http and the uTLS fhttp2 h2 transport) run with
	// DisableCompression=true, so neither auto-injects "gzip" / "gzip, deflate, br" when
	// the header is absent (that auto-injection would itself be a fingerprint tell). Any
	// upstream Content-Encoding is decompressed by the relay's unwrapResponseEncoding, so
	// omitting the request header never leaves the SSE/JSON reader on compressed bytes.
	req.Header.Set("Authorization", "Bearer "+key)

	targetURL, err := xurl.JoinOpenAIPath(baseUrl, "/v1/responses")
	if err != nil {
		return nil, fmt.Errorf("failed to join openai responses url: %w", err)
	}
	req.URL, err = req.URL.Parse(targetURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse openai responses url: %w", err)
	}
	mergeInboundQuery(req.URL, request.Query)
	req.Method = http.MethodPost

	return req, nil
}

func (o *ResponseOutbound) TransformResponse(ctx context.Context, response *http.Response) (*model.InternalLLMResponse, error) {
	if response == nil {
		return nil, fmt.Errorf("response is nil")
	}

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	if len(body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	// Check for error response
	if response.StatusCode >= 400 {
		var errResp struct {
			Error model.ErrorDetail `json:"error"`
		}
		if err := json.Unmarshal(body, &errResp); err == nil && errResp.Error.Message != "" {
			return nil, &model.ResponseError{
				StatusCode: response.StatusCode,
				Detail:     errResp.Error,
			}
		}
		return nil, fmt.Errorf("HTTP error %d: %s", response.StatusCode, string(body))
	}

	var resp ResponsesResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal responses api response: %w", err)
	}
	if errResp := responsesResponseInternalError(&resp); errResp != nil {
		return nil, errResp
	}
	if resp.Status == nil {
		if len(resp.Output) == 0 {
			return nil, fmt.Errorf("responses api response is incomplete: missing status and output")
		}
	} else {
		switch strings.ToLower(strings.TrimSpace(*resp.Status)) {
		case "completed", "incomplete":
		default:
			return nil, fmt.Errorf("responses api response is incomplete: status %q is not terminal", *resp.Status)
		}
	}

	// Convert to internal response
	o.upstreamTerminalSeen = true
	result := convertToLLMResponseFromResponses(&resp, !o.skipResponseMetadata)
	captureResponsesImageUsage(result.Usage, body, false)
	return result, nil
}

// responsesResponseInternalError turns an error carried inside an HTTP 2xx
// Responses JSON body into a real outbound error. Some compatible gateways
// answer 200 with {"error":{...}} or a failed/cancelled status; treating that
// as a normal response would make the inbound writer fabricate a completed
// empty reply.
func responsesResponseInternalError(resp *ResponsesResponse) *model.ResponseError {
	if resp == nil {
		return nil
	}
	status := ""
	if resp.Status != nil {
		status = strings.ToLower(strings.TrimSpace(*resp.Status))
	}
	failedStatus := status == "failed" || status == "error" || status == "cancelled"
	if resp.Error == nil && !failedStatus {
		return nil
	}
	detail := model.ErrorDetail{}
	if resp.Error != nil {
		detail.Code = strings.TrimSpace(string(resp.Error.Code))
		detail.Type = strings.TrimSpace(resp.Error.Type)
		detail.Message = strings.TrimSpace(resp.Error.Message)
	}
	if failedStatus {
		if detail.Message == "" {
			detail.Message = "responses api response status " + status
		}
		if detail.Type == "" {
			detail.Type = "upstream_error"
		}
	}
	if detail.Message == "" {
		detail.Message = "responses api response contained an internal error"
	}
	return &model.ResponseError{Detail: detail}
}
