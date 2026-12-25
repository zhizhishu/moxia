package authropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

type MessageOutbound struct {
	// Stream state tracking
	streamID       string
	streamModel    string
	streamUsage    *model.Usage
	streamRawUsage *anthropicModel.Usage
	toolIndex      int
	toolCalls      map[int]*model.ToolCall
	blocks         map[int64]*messagesBlockState
	initialized    bool
}

func (o *MessageOutbound) TransformRequest(ctx context.Context, request *model.InternalLLMRequest, baseUrl, key string) (*http.Request, error) {
	if request == nil {
		return nil, fmt.Errorf("request is nil")
	}

	// Resolve the actual authorized Messages contract before any shaping: a
	// newer contract rejects forbidden sampling fields locally instead of
	// silently dropping them or downgrading the version header.
	contract := resolveMessagesContract(request)
	if err := validateMessagesContract(request, contract); err != nil {
		return nil, err
	}

	// Convert to Anthropic request format
	anthropicReq := convertToAnthropicRequest(request)

	// Official Anthropic no longer accepts an explicit "disabled" thinking type on
	// its current models: api.anthropic.com answers 400 `"thinking.type.disabled" is
	// not supported for this model. Use "thinking.type.adaptive" and
	// "output_config.effort" to control thinking behavior.` Omitting the field means
	// the same thing (no extended thinking) and is accepted everywhere, so drop it —
	// but ONLY for official bases. Third-party relays keep the byte-exact claude-cli
	// shape they fingerprint on, where an explicit {"type":"disabled"} is expected.
	if isOfficialAnthropicBase(baseUrl) && anthropicReq.Thinking != nil &&
		anthropicReq.Thinking.Type == anthropicModel.ThinkingTypeDisabled {
		anthropicReq.Thinking = nil
	} else {
		rewriteNativeDisabledForNoDisableModel(request, anthropicReq)
	}

	// Use a JSON encoder with HTML escaping disabled to match the real Claude
	// CLI's Node.js JSON.stringify output. Go default json.Marshal escapes <, >,
	// & as \u003c/\u003e/\u0026 — captured wire evidence (forward.jsonl) shows
	// this causes a confirmed body delta vs genuine CLI (short +5B, long +560B).
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(anthropicReq); err != nil {
		return nil, fmt.Errorf("failed to marshal anthropic request: %w", err)
	}
	body := bytes.TrimRight(buf.Bytes(), "\n")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	// Claude Code keeps Accept as application/json and uses the JSON `stream`
	// flag to request SSE. Some routers key their Claude device/profile
	// emulation on that client shape, so do not switch Accept for stream=true.
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Anthropic-Version", contract.Version)
	applyAnthropicAuthHeaders(req, baseUrl, key)
	// Advertise the same encoding preference as the genuine claude-cli
	// (gzip, deflate, br, zstd) on EVERY request — stream or not. The real CLI sends
	// this header unconditionally; gating it on stream=true made the Claude 1M
	// non-stream fallback (the documented 502/503/504/520 retry-once path) emit a
	// request no genuine CLI would ever send (packet-verified 2026-09-24: every
	// stream=false capture lacked Accept-Encoding while every stream=true capture had
	// it). Because this header is set manually, Go's transport will NOT
	// auto-decompress, so the relay unwraps any upstream Content-Encoding before the
	// SSE reader / JSON parser (unwrapResponseEncoding). Anthropic does not compress
	// text/event-stream bodies in practice, so the unwrap is a no-op on the common path.
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	for _, beta := range request.TransformOptions.AnthropicBetas {
		addAnthropicBetaHeader(req.Header, beta)
	}
	if model.AnthropicRequestWantsOneMillionBeta(request) {
		addAnthropicBetaHeader(req.Header, model.AnthropicOneMillionBeta)
	}

	// Parse and set URL
	targetURL, err := xurl.JoinAnthropicPath(baseUrl, "/v1/messages")
	if err != nil {
		return nil, fmt.Errorf("failed to join anthropic messages url: %w", err)
	}
	parsedUrl, err := url.Parse(targetURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse base url: %w", err)
	}

	// Merge inbound query params without dropping provider-specific base URL
	// params such as CPA's beta switches.
	if request.Query != nil {
		q := parsedUrl.Query()
		for key, values := range request.Query {
			q.Del(key)
			for _, value := range values {
				q.Add(key, value)
			}
		}
		parsedUrl.RawQuery = q.Encode()
	}
	req.URL = parsedUrl

	return req, nil
}

func addAnthropicBetaHeader(headers http.Header, beta string) {
	beta = strings.TrimSpace(beta)
	if beta == "" {
		return
	}
	existing := strings.Split(headers.Get("Anthropic-Beta"), ",")
	seen := map[string]bool{}
	values := make([]string, 0, len(existing)+1)
	for _, item := range existing {
		item = strings.TrimSpace(item)
		if item == "" || seen[strings.ToLower(item)] {
			continue
		}
		seen[strings.ToLower(item)] = true
		values = append(values, item)
	}
	if !seen[strings.ToLower(beta)] {
		values = append(values, beta)
	}
	headers.Set("Anthropic-Beta", strings.Join(values, ","))
}

func applyAnthropicAuthHeaders(req *http.Request, baseURL, key string) {
	key = strings.TrimSpace(key)
	if req == nil || key == "" {
		return
	}
	req.Header.Set("X-API-Key", key)
	if shouldSendAnthropicBearerAuth(baseURL) {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

// isOfficialAnthropicBase reports whether baseURL points at Anthropic's own API
// (api.anthropic.com and its subdomains) rather than a third-party relay.
func isOfficialAnthropicBase(baseURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return false
	}
	return host == "api.anthropic.com" || strings.HasSuffix(host, ".anthropic.com")
}

func shouldSendAnthropicBearerAuth(baseURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	if strings.ToLower(parsed.Hostname()) == "" {
		return false
	}
	return !isOfficialAnthropicBase(baseURL)
}

func (o *MessageOutbound) TransformResponse(ctx context.Context, response *http.Response) (*model.InternalLLMResponse, error) {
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
		var errResp anthropicModel.AnthropicError
		if err := json.Unmarshal(body, &errResp); err == nil && errResp.Error.Message != "" {
			return nil, &model.ResponseError{
				StatusCode: response.StatusCode,
				Detail: model.ErrorDetail{
					Message: errResp.Error.Message,
					Type:    errResp.Error.Type,
				},
			}
		}
		return nil, fmt.Errorf("HTTP error %d: %s", response.StatusCode, string(body))
	}

	var anthropicResp anthropicModel.Message
	if err := json.Unmarshal(body, &anthropicResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal anthropic response: %w", err)
	}

	// Convert to internal response
	return convertToLLMResponse(&anthropicResp), nil
}
