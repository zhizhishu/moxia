package mcpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zhizhishu/moxia/internal/batchimage/staticsvg"
)

type imageResponseItem struct {
	Role    string `json:"role"`
	B64JSON string `json:"b64_json"`
	URL     string `json:"url"`
}

// Borrow the bounded wire slice for this call only; RawMessage would copy an
// entire additional 130 MiB array before per-item checks even start.
type borrowedArray []byte

func (a *borrowedArray) UnmarshalJSON(raw []byte) error { *a = raw; return nil }

func formatImageResponse(payload []byte, model string, budgets imageBudgets) *mcp.CallToolResult {
	var response struct {
		Data borrowedArray `json:"data"`
	}
	if json.Unmarshal(payload, &response) != nil {
		return toolError(502, "image response contained no images")
	}
	dec := json.NewDecoder(bytes.NewReader(response.Data))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return toolError(502, "image response contained no images")
	}
	result := &mcp.CallToolResult{Content: []mcp.Content{}}
	total, skipped := 0, 0
	var notes []string
	for i := 0; dec.More(); i++ {
		// Result bytes alone do not bound the number of tiny JSON entries.
		if i >= 512 {
			notes = append(notes, "remaining entries exceed the artifact count limit")
			skipped++
			break
		}
		var item imageResponseItem
		var content mcp.Content
		var size int
		err := dec.Decode(&item)
		if err != nil {
			err = errors.New("invalid image item")
		} else {
			content, size, err = imageArtifact(item, budgets, total)
		}
		if err != nil {
			skipped++
			if len(notes) < 12 {
				notes = append(notes, fmt.Sprintf("data[%d]: %s", i, err))
			}
			continue
		}
		total += size
		result.Content = append(result.Content, content)
	}
	delivered := len(result.Content)
	details := strings.Join(notes, "; ")
	if delivered == 0 {
		if details == "" {
			details = "image response contained no images"
		}
		return toolError(502, details)
	}
	summary := fmt.Sprintf("Returned %d image(s) using %s. Billed to your Moxia API key.", delivered, model)
	if skipped > 0 {
		summary += fmt.Sprintf(" Skipped %d invalid or excess artifact(s): %s", skipped, details)
	}
	result.Content = append(result.Content, &mcp.TextContent{Text: summary})
	return result
}

func imageArtifact(item imageResponseItem, budgets imageBudgets, total int) (mcp.Content, int, error) {
	var meta mcp.Meta
	if len(item.Role) > 0 && len(item.Role) <= 64 {
		meta = mcp.Meta{"role": item.Role}
	}
	encoded, declared := item.B64JSON, ""
	if encoded == "" {
		if item.URL == "" {
			return nil, 0, errors.New("contained neither b64_json nor url")
		}
		if !strings.HasPrefix(item.URL, "data:") {
			if len(item.URL) > 8192 {
				return nil, 0, errors.New("image URL too long")
			}
			if _, err := parseImageResponseURL(item.URL); err != nil {
				return nil, 0, errors.New("not a valid http(s) image URL")
			}
			return &mcp.TextContent{Text: item.URL, Meta: meta}, 0, nil // Never fetch a remote URL.
		}
		head, b64, ok := strings.Cut(item.URL, ";base64,")
		if !ok || !strings.HasPrefix(head, "data:image/") {
			return nil, 0, errors.New("invalid image data URI")
		}
		encoded, declared = b64, strings.TrimPrefix(head, "data:")
	}
	size, err := decodedBase64Size(encoded)
	if err != nil {
		return nil, 0, errors.New("b64_json is not valid base64")
	}
	if size > budgets.outputSingle {
		return nil, 0, fmt.Errorf("per-image output limit %s exceeded. Reduce n/size or request output_format=webp/jpeg", formatByteSize(budgets.outputSingle))
	}
	if size > budgets.outputTotal-total {
		return nil, 0, fmt.Errorf("output budget %s exceeded. Reduce n/size or request output_format=webp/jpeg", formatByteSize(budgets.outputTotal))
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)), data); err != nil {
		return nil, 0, errors.New("invalid base64")
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/x-icon":
	default:
		if !staticsvg.Valid(data) {
			return nil, 0, errors.New("unsupported or unsafe image type")
		}
		mime = "image/svg+xml"
	}
	if declared != "" && !strings.EqualFold(declared, mime) {
		return nil, 0, errors.New("data URI MIME differs from image bytes")
	}
	if mime == "image/svg+xml" {
		return &mcp.EmbeddedResource{Meta: meta, Resource: &mcp.ResourceContents{URI: fmt.Sprintf("urn:sha256:%x", sha256.Sum256(data)), MIMEType: mime, Blob: data}}, size, nil
	}
	return &mcp.ImageContent{Meta: meta, Data: data, MIMEType: mime}, size, nil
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
