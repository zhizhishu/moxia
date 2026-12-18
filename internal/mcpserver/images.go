package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// maxOutputImageBytes is the raw decoded byte budget for all images in one
	// tool response. Base64 on the loopback wire is about 4/3 of this.
	maxOutputImageBytes = 96 << 20
	// maxSingleOutputImageBytes is the per-image share of that budget. A single
	// image cannot consume more than the whole response budget.
	maxSingleOutputImageBytes = 48 << 20
	// maxImageResponseWireBytes covers the base64 expansion of the 96 MiB raw
	// budget (128 MiB) plus 2 MiB of JSON/URL framing. The loopback writer
	// enforces this while capturing, so an oversized upstream body is never
	// buffered in full.
	maxImageResponseWireBytes = maxOutputImageBytes*4/3 + (2 << 20)
)

// imageBudgets is passed by value so tests can exercise small limits without
// mutating process-wide knobs.
type imageBudgets struct {
	inboundPerImage int
	inboundTotal    int
	outputTotal     int
	outputSingle    int
	responseWire    int
}

func defaultImageBudgets() imageBudgets {
	return imageBudgets{
		inboundPerImage: maxInboundImageBytes,
		inboundTotal:    maxInboundImageTotalBytes,
		outputTotal:     maxOutputImageBytes,
		outputSingle:    maxSingleOutputImageBytes,
		responseWire:    maxImageResponseWireBytes,
	}
}

func imageTool(edit bool) *mcp.Tool {
	properties := map[string]any{
		"prompt": map[string]any{
			"type":        "string",
			"description": "Text prompt describing the image to generate.",
		},
		"model": map[string]any{
			"type":        "string",
			"description": "Model name. Defaults to the server's MCP default model and must be enabled for your API key.",
		},
		"size": map[string]any{
			"type":        "string",
			"description": "Optional pixel dimensions supported by the selected model (for example 1024x1024). Supported sizes vary by model.",
		},
		"quality": map[string]any{
			"type":        "string",
			"description": "Optional quality hint supported by the selected model (for example high). Supported values vary by model.",
		},
		"n": map[string]any{
			"type":        "integer",
			"minimum":     1,
			"maximum":     4,
			"description": "Number of images to return (1-4). Models may impose a lower limit.",
		},
		"background": map[string]any{
			"type":        "string",
			"description": "Optional background hint supported by some models (for example transparent or opaque).",
		},
		"output_format": map[string]any{
			"type":        "string",
			"description": "Optional output encoding supported by some models (for example png, jpeg, or webp).",
		},
		"aspect_ratio": map[string]any{
			"type":        "string",
			"description": "Optional aspect ratio supported by some models (for example 1:1 or 16:9). Supported ratios vary by model.",
		},
		"response_format": map[string]any{
			"type":        "string",
			"description": "Optional response shape supported by some upstreams: b64_json for inline image bytes (default) or url for links.",
		},
	}
	for k, hint := range map[string]string{"image_size": "Native resolution tier or supported dimensions.", "task": "Image operation, e.g. UPSCALE or SVG_LAYERING.", "complexity": "Image planning effort.", "input_fidelity": "Reference fidelity, if supported."} {
		properties[k] = map[string]any{"type": "string", "description": hint}
	}
	properties["advanced"] = advancedSchema()
	required := []string{"prompt"}
	name, description := "generate_image", "Generate images from a prompt. Supported parameter values depend on the selected model and are passed through unchanged. Billed to your Moxia API key."
	if edit {
		name, description = "edit_image", "Edit 1–16 images supplied as base64 or data URLs. Supported parameter values depend on the selected model and are passed through unchanged. Billed to your Moxia API key."
		properties["prompt"] = map[string]any{
			"type":        "string",
			"description": "Text prompt describing the edit; optional only for UPSCALE.",
		}
		properties["images"] = map[string]any{
			"type":        "array",
			"minItems":    1,
			"maxItems":    maxInboundImages,
			"description": "Reference images to edit.",
			"items": map[string]any{
				"type":        "string",
				"description": "Base64 or data:image/...;base64,... image bytes. URLs and local filesystem paths are rejected.",
			},
		}
		properties["mask"] = map[string]any{
			"type":        "string",
			"description": "Optional base64 or data URL mask image; must be supplied together with images.",
		}
		required = []string{"images"}
	} else {
		properties["style"] = map[string]any{
			"type":        "string",
			"description": "Optional model-specific style hint. Supported values, if any, depend on the selected model.",
		}
	}
	return &mcp.Tool{Name: name, Description: description, InputSchema: map[string]any{
		"type": "object", "properties": properties, "required": required, "additionalProperties": false,
	}}
}

// callImage keeps the shared API used by server.go: it performs one image tool
// call with the production budgets.
func callImage(ctx context.Context, loopback http.Handler, caller *http.Request, raw json.RawMessage, edit bool) *mcp.CallToolResult {
	return callImageWithBudgets(ctx, loopback, caller, raw, edit, defaultImageBudgets())
}

func callImageWithBudgets(ctx context.Context, loopback http.Handler, caller *http.Request, raw json.RawMessage, edit bool, budgets imageBudgets) *mcp.CallToolResult {
	input, refs, failure := parseImageInputWithBudgets(raw, edit, budgets)
	if failure != nil {
		return failure
	}
	path, contentType, body, failure := buildImageRequestBody(input, refs, edit, budgets)
	if failure != nil {
		return failure
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	status, payload, err := callLoopback(ctx, loopback, caller, http.MethodPost, path, contentType, body, budgets.responseWire)
	if err != nil {
		return imageLoopbackError(err, budgets)
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return upstreamToolError(status, payload)
	}
	return formatImageResponse(payload, input.Model, budgets)
}

func imageLoopbackError(err error, budgets imageBudgets) *mcp.CallToolResult {
	switch {
	case errors.Is(err, errResponseTooLarge):
		return toolError(http.StatusBadGateway, fmt.Sprintf("image response exceeded the %s wire capture limit. Reduce n/size or request output_format=webp/jpeg.", formatByteSize(budgets.responseWire)))
	case errors.Is(err, context.Canceled):
		return toolError(mcpStatusClientClosedRequest, "request canceled by client")
	case errors.Is(err, context.DeadlineExceeded):
		return toolError(http.StatusGatewayTimeout, "request timed out before the image relay responded")
	default:
		return toolError(http.StatusInternalServerError, "cannot create the image relay request")
	}
}
