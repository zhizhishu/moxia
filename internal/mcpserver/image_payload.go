package mcpserver

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var errImageBase64 = errors.New("must be valid base64; URLs and local paths are not supported")

// inboundImageRef is one preflighted inbound image. encoded is the base64 payload
// without a data URL prefix and size is its exact decoded byte length.
type inboundImageRef struct {
	field   string
	encoded string
	size    int
}

// preflightInboundImages validates every reference image and the optional mask
// and checks both budgets before anything is decoded or a multipart writer is
// created. Errors name the exact field (images[2], mask) but never echo the
// caller's value.
func preflightInboundImages(input *imageInput, budgets imageBudgets) ([]inboundImageRef, *mcp.CallToolResult) {
	values := input.imageValues()
	refs := make([]inboundImageRef, 0, len(values)+1)
	total := 0
	add := func(field, value string) *mcp.CallToolResult {
		encoded, err := imageBase64Payload(value)
		if err != nil {
			return toolError(http.StatusBadRequest, fmt.Sprintf("%s %s", field, err.Error()))
		}
		size, err := decodedBase64Size(encoded)
		if err != nil {
			return toolError(http.StatusBadRequest, fmt.Sprintf("%s %s", field, err.Error()))
		}
		if size > budgets.inboundPerImage {
			return toolError(http.StatusRequestEntityTooLarge, fmt.Sprintf("%s is %s; the per-image limit is %s. Supply a smaller reference image.", field, formatByteSize(size), formatByteSize(budgets.inboundPerImage)))
		}
		refs = append(refs, inboundImageRef{field: field, encoded: encoded, size: size})
		total += size
		return nil
	}
	for i, value := range values {
		if failure := add(fmt.Sprintf("images[%d]", i), value); failure != nil {
			return nil, failure
		}
	}
	if input.Mask != nil {
		if failure := add("mask", input.maskValue()); failure != nil {
			return nil, failure
		}
	}
	if total > budgets.inboundTotal {
		return nil, toolError(http.StatusRequestEntityTooLarge, fmt.Sprintf("images and mask total %s; the combined inbound limit is %s. Reduce the number or size of reference images.", formatByteSize(total), formatByteSize(budgets.inboundTotal)))
	}
	return refs, nil
}

func imageBase64Payload(value string) (string, error) {
	value = strings.Trim(value, "\r\n")
	if value == "" {
		return "", errors.New("must be a non-empty base64 or data URL image")
	}
	if strings.HasPrefix(value, "data:") {
		_, encoded, ok := strings.Cut(value, ";base64,")
		if !ok || encoded == "" {
			return "", errors.New("must be a base64 data URL (data:image/...;base64,...)")
		}
		return encoded, nil
	}
	return value, nil
}

// decodedBase64Size validates standard base64 without allocating the decoded
// bytes and returns the exact decoded length. Only CR and LF are ignored,
// matching base64.StdEncoding.DecodeString's newline handling; every other
// whitespace byte is invalid. The returned size is the decoded byte count
// excluding those newlines and is checked before decoding.
func decodedBase64Size(encoded string) (int, error) {
	significant := 0
	padding := 0
	inPadding := false
	for i := 0; i < len(encoded); i++ {
		value := encoded[i]
		if value == '\r' || value == '\n' {
			continue
		}
		significant++
		if value == '=' {
			inPadding = true
			padding++
			if padding > 2 {
				return 0, errImageBase64
			}
			continue
		}
		if inPadding || !isBase64Byte(value) {
			return 0, errImageBase64
		}
	}
	if significant == 0 || significant%4 != 0 {
		return 0, errImageBase64
	}
	size := significant/4*3 - padding
	if size <= 0 {
		return 0, errImageBase64
	}
	return size, nil
}

func isBase64Byte(value byte) bool {
	return value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || value == '+' || value == '/'
}

func formatByteSize(size int) string {
	if size < 0 {
		size = 0
	}
	const mebibyte = 1 << 20
	if size >= mebibyte {
		if size%mebibyte == 0 {
			return fmt.Sprintf("%d MiB", size/mebibyte)
		}
		return fmt.Sprintf("%.1f MiB", float64(size)/float64(mebibyte))
	}
	return fmt.Sprintf("%d bytes", size)
}

func decodeInboundImage(ref inboundImageRef, budgets imageBudgets) ([]byte, string, error) {
	data, err := base64.StdEncoding.DecodeString(ref.encoded)
	if err != nil || len(data) == 0 {
		return nil, "", fmt.Errorf("%s must contain valid base64", ref.field)
	}
	if len(data) > budgets.inboundPerImage {
		return nil, "", fmt.Errorf("%s exceeds the per-image limit", ref.field)
	}
	contentType := http.DetectContentType(data)
	switch contentType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return data, contentType, nil
	default:
		return nil, "", fmt.Errorf("%s must be a PNG, JPEG, WebP, or GIF image", ref.field)
	}
}

type imageMultipartField struct {
	name  string
	value string
}

func imageMultipartFields(input *imageInput) []imageMultipartField {
	fields := []imageMultipartField{
		{name: "model", value: input.Model},
		{name: "prompt", value: input.Prompt},
		{name: "size", value: input.Size},
		{name: "quality", value: input.Quality},
	}
	if input.N != nil {
		fields = append(fields, imageMultipartField{name: "n", value: strconv.Itoa(*input.N)})
	}
	for k, v := range input.optionFields() {
		fields = append(fields, imageMultipartField{name: k, value: fmt.Sprint(v)})
	}
	return append(fields,
		imageMultipartField{name: "background", value: input.Background},
		imageMultipartField{name: "output_format", value: input.OutputFormat},
		imageMultipartField{name: "aspect_ratio", value: input.AspectRatio},
		imageMultipartField{name: "response_format", value: input.ResponseFormat},
	)
}

// buildImageRequestBody encodes either the JSON generations body or the
// multipart edits body. Reference images were already preflighted, so decoding
// here is bounded and a budget failure can only happen if the preflight was
// bypassed.
func buildImageRequestBody(input *imageInput, refs []inboundImageRef, edit bool, budgets imageBudgets) (string, string, *bytes.Buffer, *mcp.CallToolResult) {
	if !edit {
		wire := *input
		wire.Advanced = nil
		payload, err := json.Marshal(struct {
			*imageInput
			*advancedImageArgs
		}{&wire, input.Advanced})
		if err != nil {
			return "", "", nil, toolError(http.StatusInternalServerError, "cannot encode image request")
		}
		return "/v1/images/generations", "application/json", bytes.NewBuffer(payload), nil
	}
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for _, field := range imageMultipartFields(input) {
		if field.value == "" {
			continue
		}
		if err := writer.WriteField(field.name, field.value); err != nil {
			return "", "", nil, toolError(http.StatusInternalServerError, "cannot encode image request")
		}
	}
	for _, ref := range refs {
		data, contentType, err := decodeInboundImage(ref, budgets)
		if err != nil {
			return "", "", nil, toolError(http.StatusBadRequest, err.Error())
		}
		name := "image"
		if ref.field == "mask" {
			name = "mask"
		}
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s.%s"`, name, name, strings.TrimPrefix(contentType, "image/")))
		header.Set("Content-Type", contentType)
		part, err := writer.CreatePart(header)
		if err != nil {
			return "", "", nil, toolError(http.StatusInternalServerError, "cannot encode image")
		}
		if _, err := part.Write(data); err != nil {
			return "", "", nil, toolError(http.StatusInternalServerError, "cannot encode image")
		}
	}
	if err := writer.Close(); err != nil {
		return "", "", nil, toolError(http.StatusInternalServerError, "cannot encode image request")
	}
	return "/v1/images/edits", writer.FormDataContentType(), &buffer, nil
}
