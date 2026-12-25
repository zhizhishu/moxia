package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	resp "github.com/zhizhishu/moxia/internal/httperror"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// maxClientRequestBodyBytes caps the client request body on the chat/messages/responses
// path. A single authenticated tenant could otherwise io.ReadAll a multi-GB upload and
// balloon gateway memory (the image/video generation paths already spill to disk via
// bodycache). 512 MiB is far beyond any real text + inline-media request on these endpoints
// — even a heavy multimodal vision request with many base64 images — so it only trips on
// pathological payloads.
// Aligned with new-api MAX_REQUEST_BODY_MB default (128): reject oversized client
// bodies early instead of accepting up to 512 MiB and letting a strict upstream
// (vercel AI Gateway) 413 after the proxy already paid the parse/memory cost.
const maxClientRequestBodyBytes = 128 << 20

// Use fixed audit categories: arbitrary decoder errors may contain private input.
func formatPreRoutingUnparsableError(stage string, err error) string {
	const prefix = "request body rejected before routing"
	if err == nil {
		return prefix
	}
	switch stage {
	case "read":
		var maxErr *http.MaxBytesError
		switch {
		case errors.As(err, &maxErr):
			return prefix + " (read): body too large"
		case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
			return prefix + " (read): unexpected EOF"
		case errors.Is(err, context.Canceled):
			return prefix + " (read): context canceled"
		case errors.Is(err, context.DeadlineExceeded):
			return prefix + " (read): deadline exceeded"
		default:
			return prefix + " (read): body read failed"
		}
	case "parse":
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syntaxErr):
			return prefix + " (parse): invalid JSON"
		case errors.As(err, &typeErr):
			return prefix + " (parse): invalid JSON field type"
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return prefix + " (parse): empty or truncated JSON"
		default:
			return prefix + " (parse): inbound request decode failed"
		}
	default:
		return prefix
	}
}

// Return a client error only for known transport or decoder failures.
func inboundFailureStatus(stage string, err error) int {
	var tooLarge *http.MaxBytesError
	var syntax *json.SyntaxError
	var wrongType *json.UnmarshalTypeError
	switch {
	case errors.As(err, &tooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, context.Canceled):
		return statusClientClosedRequest
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, context.DeadlineExceeded):
		return http.StatusBadRequest
	case stage == "parse" && (errors.As(err, &syntax) || errors.As(err, &wrongType)):
		return http.StatusBadRequest
	}
	// The union-type JSON decoders currently return these untyped sentinels.
	if stage == "parse" {
		for e := err; e != nil; e = errors.Unwrap(e) {
			switch e.Error() {
			case "model is required", "gemini request model is required", "invalid system prompt format",
				"invalid input format", "invalid tool choice format", "invalid tool choice type", "invalid stop type", "invalid content type":
				return http.StatusBadRequest
			}
		}
	}
	return http.StatusInternalServerError
}

func rejectInboundFailure(c *gin.Context, kind inbound.InboundType, stage string, err error) {
	status := inboundFailureStatus(stage, err)
	label := formatPreRoutingUnparsableError(stage, err)
	public := label
	if status == http.StatusRequestEntityTooLarge {
		public = "request body too large"
	}
	resp.Error(c, status, public)
	// A canceled client cannot take its pre-routing audit row with it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 2*time.Second)
	defer cancel()
	savePreRoutingFailureRelayLog(ctx, c, kind, nil, preRoutingRequestUnparsable, dbmodel.RelayLogErrorCodeRequestUnparsable, status, label)
}

// parseRequest 解析并验证入站请求
func parseRequest(inboundType inbound.InboundType, c *gin.Context) (*model.InternalLLMRequest, model.Inbound, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxClientRequestBodyBytes)
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		rejectInboundFailure(c, inboundType, "read", err)
		return nil, nil, err
	}

	inAdapter := inbound.Get(inboundType)
	internalRequest, err := inAdapter.TransformRequest(c.Request.Context(), body)
	if internalRequest != nil {
		internalRequest.RawInboundBodyBytes = len(body)
	}
	if err != nil {
		rejectInboundFailure(c, inboundType, "parse", err)
		return nil, nil, err
	}

	// A genuine claude CLI carries its beta set in the Anthropic-Beta HEADER, not
	// the body-level `betas` field the inbound transformer also accepts — so for
	// anthropic inbound, merge the header values into TransformOptions.AnthropicBetas.
	// Downstream consumers (the mid-conversation-system message placement gate, the
	// outbound beta merge) then see the client's real betas; every emitter dedupes,
	// so nothing double-appends.
	if inboundType == inbound.InboundTypeAnthropic {
		if version := strings.TrimSpace(c.Request.Header.Get("Anthropic-Version")); version != "" {
			internalRequest.TransformOptions.AnthropicVersion = version
		}
		for _, raw := range strings.Split(c.Request.Header.Get("Anthropic-Beta"), ",") {
			if beta := strings.TrimSpace(raw); beta != "" {
				internalRequest.TransformOptions.AnthropicBetas = append(
					internalRequest.TransformOptions.AnthropicBetas, beta)
			}
		}
	}

	// Pass through the original query parameters, but strip the client's auth params
	// (?key=/?api_key=/... = the client's Octopus key) so they never leak to the
	// upstream provider; provider-specific switches (beta/alt/...) are preserved.
	clientQuery := c.Request.URL.Query()
	for qk := range clientQuery {
		switch strings.ToLower(strings.TrimSpace(qk)) {
		case "key", "api_key", "apikey", "access_token":
			clientQuery.Del(qk)
		}
	}
	internalRequest.Query = clientQuery
	internalRequest.RawRequest = append([]byte(nil), body...)

	if err := internalRequest.Validate(); err == nil && requestHasNoEffectiveInput(internalRequest) {
		err = errors.New("either messages or input is required")
		if maybeHandleCursorEmptyAnthropicProbe(c, inboundType, internalRequest, body, err) {
			return nil, nil, err
		}
		if maybeHandleCursorEmptyOpenAIProbe(c, inboundType, internalRequest, body, err) {
			return nil, nil, err
		}
		saveClientValidationRelayLog(c.Request.Context(), c, inboundType, internalRequest, body, err)
		writeRelayErrorPreStream(c, inboundType, http.StatusBadRequest, "invalid_request_error", clientValidationErrorCode(err), clientValidationErrorMessage(err))
		return nil, nil, err
	} else if err != nil {
		if maybeHandleCursorEmptyAnthropicProbe(c, inboundType, internalRequest, body, err) {
			return nil, nil, err
		}
		if maybeHandleCursorEmptyOpenAIProbe(c, inboundType, internalRequest, body, err) {
			return nil, nil, err
		}
		saveClientValidationRelayLog(c.Request.Context(), c, inboundType, internalRequest, body, err)
		writeRelayErrorPreStream(c, inboundType, http.StatusBadRequest, "invalid_request_error", clientValidationErrorCode(err), clientValidationErrorMessage(err))
		return nil, nil, err
	}

	return internalRequest, inAdapter, nil
}

func endpointNameForInbound(inboundType inbound.InboundType, requestPath string) string {
	switch inboundType {
	case inbound.InboundTypeOpenAIChat:
		return "chat"
	case inbound.InboundTypeOpenAIResponse:
		return "responses"
	case inbound.InboundTypeAnthropic:
		return "messages"
	case inbound.InboundTypeOpenAIEmbedding:
		return "embeddings"
	case inbound.InboundTypeGemini:
		if strings.Contains(requestPath, ":streamGenerateContent") {
			return "gemini_stream_generate_content"
		}
		return "gemini_generate_content"
	default:
		return cleanRelayEndpointName(requestPath)
	}
}
