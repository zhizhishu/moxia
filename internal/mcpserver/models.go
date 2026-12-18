package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zhizhishu/moxia/internal/modelcatalog"
	"github.com/zhizhishu/moxia/internal/price"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// imageModelsMaxBytes bounds the /v1/models listing fetch. The listing is small
// JSON; anything larger is not a model list we should parse.
const imageModelsMaxBytes = 8 << 20

type imageModelsInput struct{}

type imageModelPrice struct {
	ImageInputPrice     float64 `json:"image_input_price,omitempty"`
	ImageCacheReadPrice float64 `json:"image_cache_read_price,omitempty"`
	ImageOutputPrice    float64 `json:"image_output_price,omitempty"`
	TextOutputPrice     float64 `json:"text_output_price,omitempty"`
	Input               float64 `json:"input"`
	Output              float64 `json:"output"`
	CacheRead           float64 `json:"cache_read"`
	CacheWrite          float64 `json:"cache_write"`
	PerCall             float64 `json:"per_call"`
}

// imageModelCapabilities is deliberately conservative: the repository can
// positively recognise generation models, but it has no edit-capability catalog.
type imageModelCapabilities struct {
	Details    *modelcatalog.ImageCapabilities `json:"image,omitempty"`
	Generation string                          `json:"generation"` // "known" or "unknown"
	Edit       string                          `json:"edit"`       // always "unknown" for now
}

type imageModelInfo struct {
	ID              string                 `json:"id"`
	ImageGeneration bool                   `json:"image_generation"`
	Capabilities    imageModelCapabilities `json:"capabilities"`
	Priced          bool                   `json:"priced"`
	Price           *imageModelPrice       `json:"price,omitempty"`
}

type imageModelsResult struct {
	Models              []imageModelInfo `json:"models"`
	ImageModels         []string         `json:"image_models"`
	GenerateToolEnabled bool             `json:"generate_tool_enabled"`
	EditToolEnabled     bool             `json:"edit_tool_enabled"`
	Summary             string           `json:"summary"`
	Notes               []string         `json:"notes"`
}

func imageModelsTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        "list_image_models",
		Description: "List the models visible to this API key and access plan. Marks models the repository recognises as image-generation models and shows price-catalog hints. Edit support is not declared by the catalog, so verify an edit request before relying on it.",
		InputSchema: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
	}
}

// decodeImageModelsArguments enforces the tool's empty-object input contract.
func decodeImageModelsArguments(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var input imageModelsInput
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	return decoder.Decode(&input)
}

// listImageModels reads the caller's own GET /v1/models through the existing
// loopback, so API-key restrictions and the X-Moxia-Plan/X-Moxia-Group header
// selection stay exactly the ones enforced by the public endpoint. It never
// supplements the response with global catalog models.
func listImageModels(ctx context.Context, loopback http.Handler, caller *http.Request) *mcp.CallToolResult {
	status, payload, err := callLoopback(ctx, loopback, caller, http.MethodGet, "/v1/models", "application/json", nil, imageModelsMaxBytes)
	if err != nil {
		switch {
		case errors.Is(err, errResponseTooLarge):
			return toolError(http.StatusBadGateway, "model list response exceeded the size limit")
		case errors.Is(err, context.Canceled):
			return toolError(mcpStatusClientClosedRequest, "request canceled by client")
		case errors.Is(err, context.DeadlineExceeded):
			return toolError(http.StatusGatewayTimeout, "model list request timed out")
		default:
			return toolError(http.StatusBadGateway, "model list request failed")
		}
	}
	if status < 200 || status >= 300 {
		return upstreamToolError(status, payload)
	}
	var response struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &response); err != nil {
		return toolError(502, "model list response was not valid JSON")
	}
	ids := make([]string, 0, len(response.Data))
	for _, item := range response.Data {
		ids = append(ids, item.ID)
	}
	result := buildImageModelsResult(ids)
	encoded, err := json.Marshal(result)
	if err != nil {
		return toolError(500, "cannot encode model list")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}}}
}

func buildImageModelsResult(ids []string) imageModelsResult {
	result := imageModelsResult{
		Models:              []imageModelInfo{},
		ImageModels:         []string{},
		GenerateToolEnabled: true,
		EditToolEnabled:     true,
		Notes:               imageModelsNotes(),
	}
	seen := make(map[string]struct{}, len(ids))
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		imageGeneration := imageGenerationModel(id)
		entry := imageModelInfo{
			ID:              id,
			ImageGeneration: imageGeneration,
			Capabilities: imageModelCapabilities{
				Generation: "unknown",
				Edit:       "unknown",
			},
		}
		if caps, ok := modelcatalog.LookupImageCapabilities(id); ok && imageGeneration {
			entry.Capabilities.Details = &caps
		}
		if imageGeneration {
			entry.Capabilities.Generation = "known"
		}
		// GetLLMPrice resolves exactly like billing: a non-zero configured row
		// wins, otherwise the built-in price catalog is used. Only visible IDs
		// are looked up, so no hidden catalog model leaks into the response.
		if resolved := price.GetLLMPrice(id); resolved != nil {
			entry.Priced = !resolved.IsZero()
			entry.Price = &imageModelPrice{
				ImageInputPrice: resolved.ImageInputPrice, ImageCacheReadPrice: resolved.ImageCacheReadPrice,
				ImageOutputPrice: resolved.ImageOutputPrice, TextOutputPrice: resolved.TextOutputPrice,
				Input:      resolved.Input,
				Output:     resolved.Output,
				CacheRead:  resolved.CacheRead,
				CacheWrite: resolved.CacheWrite,
				PerCall:    resolved.PerCall,
			}
		}
		result.Models = append(result.Models, entry)
	}
	sort.Slice(result.Models, func(i, j int) bool {
		a, b := result.Models[i], result.Models[j]
		x, y := imageModelRank(a), imageModelRank(b)
		if x != y {
			return x < y
		}
		return a.ID < b.ID
	})
	for _, entry := range result.Models {
		if entry.ImageGeneration {
			result.ImageModels = append(result.ImageModels, entry.ID)
		}
	}
	if len(result.Models) == 0 {
		result.Summary = "No models are visible to this API key and access plan."
	} else {
		result.Summary = fmt.Sprintf("%d image-generation candidate(s) among %d visible model(s).", len(result.ImageModels), len(result.Models))
	}
	return result
}

// imageGenerationModel reuses the repository's single image-generation model
// recognition helper (catalog metadata plus the existing name rules).
func imageGenerationModel(name string) bool {
	request := &transformermodel.InternalLLMRequest{Model: name}
	return request.IsImageGenerationRequest()
}

func imageModelRank(entry imageModelInfo) int {
	if !entry.ImageGeneration {
		return 9
	}
	id := strings.ToLower(entry.ID)
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		id = id[i+1:]
	}
	for i, prefix := range []string{"gemini-nano-banana-3", "gemini-nano-banana-2.1", "gpt-image-2.6-", "gpt-image-2.5-", "gpt-image-2"} {
		if id == prefix || strings.HasPrefix(id, prefix+"-") || strings.HasSuffix(prefix, "-") && strings.HasPrefix(id, prefix) {
			return i
		}
	}
	return 8
}

func imageModelsNotes() []string {
	return []string{
		"models is exactly the set visible to this API key and access plan; global catalog models are never added.",
		"image_generation=true and capabilities.generation=known mean the repository positively recognises the model as image-generation capable. false/unknown is not proof that images are unsupported.",
		"edit support is not declared by the repository catalog: capabilities.edit is always unknown, so verify an edit request before relying on edit_image for a model.",
		"price is a billing hint resolved through the configured price row or the built-in catalog. It is not a quote and may change before the next call.",
	}
}
