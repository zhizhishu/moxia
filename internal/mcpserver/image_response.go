package mcpserver

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type imageResponseItem struct {
	B64JSON string `json:"b64_json"`
	URL     string `json:"url"`
}

type imageResponsePayload struct {
	Data []imageResponseItem `json:"data"`
}

type imageOutputPlan struct {
	b64 string
	url string
}

// formatImageResponse parses the loopback image response, preflights the raw
// output budget before decoding any base64 image, and only then allocates the
// image bytes returned to the MCP client. URLs are passed through as text and
// are never fetched.
func formatImageResponse(payload []byte, model string, budgets imageBudgets) *mcp.CallToolResult {
	var response imageResponsePayload
	if err := json.Unmarshal(payload, &response); err != nil || len(response.Data) == 0 {
		return toolError(http.StatusBadGateway, "image response contained no images")
	}
	plans := make([]imageOutputPlan, 0, len(response.Data))
	total := 0
	for i, item := range response.Data {
		switch {
		case item.B64JSON != "":
			size, err := decodedBase64Size(item.B64JSON)
			if err != nil {
				return toolError(http.StatusBadGateway, fmt.Sprintf("data[%d].b64_json is not valid base64", i))
			}
			if size > budgets.outputSingle {
				return imageOutputBudgetError(fmt.Sprintf("data[%d] is %s; the per-image output limit is %s", i, formatByteSize(size), formatByteSize(budgets.outputSingle)))
			}
			if total+size > budgets.outputTotal {
				return imageOutputBudgetError(fmt.Sprintf("the returned images total more than %s raw bytes; the output budget is %s", formatByteSize(total+size), formatByteSize(budgets.outputTotal)))
			}
			total += size
			plans = append(plans, imageOutputPlan{b64: item.B64JSON})
		case item.URL != "":
			if _, err := parseImageResponseURL(item.URL); err != nil {
				return toolError(http.StatusBadGateway, fmt.Sprintf("data[%d].url is not a valid http(s) image URL", i))
			}
			plans = append(plans, imageOutputPlan{url: item.URL})
		default:
			return toolError(http.StatusBadGateway, fmt.Sprintf("data[%d] contained neither b64_json nor url", i))
		}
	}
	result := &mcp.CallToolResult{Content: []mcp.Content{}}
	for _, plan := range plans {
		if plan.b64 == "" {
			result.Content = append(result.Content, &mcp.TextContent{Text: plan.url})
			continue
		}
		data, err := base64.StdEncoding.DecodeString(plan.b64)
		if err != nil || len(data) == 0 {
			return toolError(http.StatusBadGateway, "image response contained invalid base64 image data")
		}
		contentType := http.DetectContentType(data)
		if !strings.HasPrefix(contentType, "image/") {
			return toolError(http.StatusBadGateway, "image response contained an unsupported image type")
		}
		result.Content = append(result.Content, &mcp.ImageContent{Data: data, MIMEType: contentType})
	}
	result.Content = append(result.Content, &mcp.TextContent{Text: fmt.Sprintf("Returned %d image(s) using %s. Billed to your Moxia API key.", len(response.Data), model)})
	return result
}

func imageOutputBudgetError(detail string) *mcp.CallToolResult {
	return toolError(http.StatusBadGateway, fmt.Sprintf("image response is too large: %s. Reduce n/size, request output_format=webp/jpeg, or use response_format=url.", detail))
}

func parseImageResponseURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("empty image URL")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("unsupported image URL scheme")
	}
	if parsed.Host == "" {
		return nil, errors.New("image URL has no host")
	}
	return parsed, nil
}
