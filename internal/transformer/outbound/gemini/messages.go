package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

type MessagesOutbound struct{}

func (o *MessagesOutbound) TransformRequest(ctx context.Context, request *model.InternalLLMRequest, baseUrl, key string) (*http.Request, error) {
	// Convert internal request to Gemini format
	geminiReq := convertLLMToGeminiRequest(request)

	if err := geminiReq.ValidateImageRequest(request.Model); err != nil {
		return nil, err
	}
	body, err := json.Marshal(geminiReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal gemini request: %w", err)
	}

	// Determine if streaming
	isStream := request.Stream != nil && *request.Stream
	method := "generateContent"
	if isStream {
		method = "streamGenerateContent"
	}

	// Build path: /models/{model}:{method}
	modelName := request.Model
	if !strings.Contains(modelName, "/") {
		modelName = "models/" + modelName
	}
	targetURL, err := xurl.JoinGeminiPath(baseUrl, fmt.Sprintf("/v1beta/%s:%s", modelName, method))
	if err != nil {
		return nil, fmt.Errorf("failed to join gemini url: %w", err)
	}
	parsedUrl, err := url.Parse(targetURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse gemini url: %w", err)
	}

	q := parsedUrl.Query()
	if request.Query != nil {
		for key, values := range request.Query {
			q.Del(key)
			for _, value := range values {
				q.Add(key, value)
			}
		}
	}
	q.Set("key", key)
	if isStream {
		q.Set("alt", "sse")
	}
	parsedUrl.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, parsedUrl.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if isStream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}

	return req, nil
}

func (o *MessagesOutbound) TransformResponse(ctx context.Context, response *http.Response) (*model.InternalLLMResponse, error) {
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	if len(body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	var geminiResp model.GeminiGenerateContentResponse
	if err := json.Unmarshal(body, &geminiResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal gemini response: %w", err)
	}

	// Convert Gemini response to internal format
	return convertGeminiToLLMResponse(&geminiResp, false), nil
}

func (o *MessagesOutbound) TransformStream(ctx context.Context, eventData []byte) (*model.InternalLLMResponse, error) {
	eventData = bytes.TrimSpace(eventData)
	if len(eventData) == 0 {
		return nil, nil
	}

	// Handle [DONE] marker
	if bytes.HasPrefix(eventData, []byte("[DONE]")) {
		return &model.InternalLLMResponse{
			Object: "[DONE]",
		}, nil
	}

	// Parse Gemini streaming response
	var geminiResp model.GeminiGenerateContentResponse
	if err := json.Unmarshal(eventData, &geminiResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal gemini stream chunk: %w", err)
	}

	// Convert to internal format
	return convertGeminiToLLMResponse(&geminiResp, true), nil
}

// SanitizeNanoBananaRequest is called after channel parameter overrides and only
// on Gemini outbound. Match the final URL, not the client's requested alias.
func SanitizeNanoBananaRequest(req *http.Request) error {
	if req == nil || req.URL == nil || req.Body == nil {
		return nil
	}
	path, method, ok := strings.Cut(req.URL.Path, ":")
	if !ok || (method != "generateContent" && method != "streamGenerateContent") || !model.IsNanoBanana3(path) {
		return nil
	}
	b, err := io.ReadAll(req.Body)
	if err != nil {
		return err
	}
	if err := req.Body.Close(); err != nil {
		return err
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(b, &body); err != nil {
		return err
	}
	clean := func(m map[string]json.RawMessage) bool {
		changed := false
		for _, key := range []string{"temperature", "topP", "topK", "seed", "logprobs", "responseLogprobs", "top_p", "top_k", "response_logprobs"} {
			if _, ok := m[key]; ok {
				delete(m, key)
				changed = true
			}
		}
		return changed
	}
	changed := clean(body)
	for _, k := range []string{"generationConfig", "generation_config"} {
		if raw := body[k]; raw != nil {
			var cfg map[string]json.RawMessage
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return err
			}
			dirty := clean(cfg)
			var img model.GeminiImageConfig
			if v := cfg["imageConfig"]; v != nil {
				if err := json.Unmarshal(v, &img); err != nil {
					return err
				}
				if err := img.Validate(path); err != nil {
					return err
				}
			}
			if strings.EqualFold(img.Task, "UPSCALE") {
				delete(cfg, "thinkingConfig")
				delete(cfg, "thinking_config")
				dirty = true
			}
			if dirty {
				body[k], err = json.Marshal(cfg)
				if err != nil {
					return err
				}
				changed = true
			}
		}
	}
	if changed {
		b, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	req.Body, _ = req.GetBody()
	req.ContentLength = int64(len(b))
	return nil
}
