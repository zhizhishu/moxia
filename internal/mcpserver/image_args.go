package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

const (
	minImageN        = 1
	maxImageN        = 4
	maxInboundImages = 16

	// maxInboundImageBytes is the existing per-reference-image limit.
	maxInboundImageBytes = 20 << 20
	// maxInboundImageTotalBytes caps all reference images plus the optional mask.
	// Base64 expands 64 MiB to roughly 85.4 MiB inside the MCP JSON-RPC body,
	// leaving more than 100 MiB of the 192 MiB outer HTTP limit for JSON framing
	// and multipart overhead.
	maxInboundImageTotalBytes = 64 << 20
)

// imageInput is the strict argument shape for both image tools. Pointer fields
// are used where field presence matters: an explicitly supplied empty
// images/style/mask must be rejected on the tool that does not support it,
// while an absent field stays distinguishable from an empty one.
type imageInput struct {
	ImageSize      string             `json:"image_size,omitempty"`
	Task           string             `json:"task,omitempty"`
	Complexity     string             `json:"complexity,omitempty"`
	InputFidelity  string             `json:"input_fidelity,omitempty"`
	Advanced       *advancedImageArgs `json:"advanced,omitempty"`
	Prompt         string             `json:"prompt"`
	Model          string             `json:"model,omitempty"`
	Size           string             `json:"size,omitempty"`
	Quality        string             `json:"quality,omitempty"`
	N              *int               `json:"n,omitempty"`
	Background     string             `json:"background,omitempty"`
	OutputFormat   string             `json:"output_format,omitempty"`
	AspectRatio    string             `json:"aspect_ratio,omitempty"`
	ResponseFormat string             `json:"response_format,omitempty"`
	Style          *string            `json:"style,omitempty"`
	Images         *[]string          `json:"images,omitempty"`
	Mask           *string            `json:"mask,omitempty"`
}

func (input *imageInput) imageValues() []string {
	if input == nil || input.Images == nil {
		return nil
	}
	return *input.Images
}

func (input *imageInput) maskValue() string {
	if input == nil || input.Mask == nil {
		return ""
	}
	return *input.Mask
}

// parseImageInputWithBudgets decodes args strictly, validates the per-tool field
// set and performs the inbound image size preflight before any base64 decoding
// or multipart materialization. Budgets are a parameter (not a mutable global)
// so focused tests can exercise every boundary with tiny payloads.
func parseImageInputWithBudgets(raw json.RawMessage, edit bool, budgets imageBudgets) (*imageInput, []inboundImageRef, *mcp.CallToolResult) {
	input, err := decodeImageArgs(raw)
	if err != nil {
		return nil, nil, toolError(http.StatusBadRequest, err.Error())
	}
	normalizeImageInput(input)
	if err := validateImageInput(input, edit); err != nil {
		return nil, nil, toolError(http.StatusBadRequest, err.Error())
	}
	var refs []inboundImageRef
	if edit {
		var failure *mcp.CallToolResult
		refs, failure = preflightInboundImages(input, budgets)
		if failure != nil {
			return nil, nil, failure
		}
	}
	if input.Model == "" {
		value, lookupErr := op.SettingGetString(model.SettingKeyMCPDefaultModel)
		if lookupErr != nil || strings.TrimSpace(value) == "" {
			return nil, nil, toolError(http.StatusServiceUnavailable, "MCP default model is unavailable")
		}
		input.Model = strings.TrimSpace(value)
	}
	if err := validateKnownImageOptions(input); err != nil {
		return nil, nil, toolError(http.StatusBadRequest, err.Error())
	}
	return input, refs, nil
}

func decodeImageArgs(raw json.RawMessage) (*imageInput, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("arguments must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var input imageInput
	if err := decoder.Decode(&input); err != nil {
		return nil, imageArgumentDecodeError(err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("arguments must contain a single JSON object")
	}
	return &input, nil
}

func imageArgumentDecodeError(err error) error {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		if typeErr.Field == "" {
			return errors.New("arguments must be a JSON object")
		}
		return fmt.Errorf("argument %q must be %s", typeErr.Field, jsonArgumentTypeName(typeErr.Field, typeErr.Type))
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return errors.New("arguments must be valid JSON")
	}
	const unknownPrefix = "json: unknown field "
	if message := err.Error(); strings.HasPrefix(message, unknownPrefix) {
		name := strings.TrimPrefix(message, unknownPrefix)
		if unquoted, unquoteErr := strconv.Unquote(name); unquoteErr == nil {
			name = unquoted
		}
		return fmt.Errorf("unknown argument %q", sanitizeArgumentName(name))
	}
	return errors.New("arguments must be a valid object")
}

func jsonArgumentTypeName(field string, valueType reflect.Type) string {
	if valueType == nil {
		return "the expected type"
	}
	if field == "images" && valueType.Kind() == reflect.String {
		return "an array of strings"
	}
	switch valueType.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "an integer"
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "a non-negative integer"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Bool:
		return "a boolean"
	case reflect.Slice:
		if valueType.Elem().Kind() == reflect.String {
			return "an array of strings"
		}
		return "an array"
	case reflect.Struct, reflect.Map:
		return "an object"
	default:
		return "the expected type"
	}
}

func sanitizeArgumentName(name string) string {
	var b strings.Builder
	written := 0
	for _, r := range name {
		if unicode.IsControl(r) {
			continue
		}
		if written >= 64 {
			break
		}
		b.WriteRune(r)
		written++
	}
	return b.String()
}

func validateImageInput(input *imageInput, edit bool) error {
	if strings.TrimSpace(input.Prompt) == "" && !(edit && input.Task == "UPSCALE") {
		return errors.New("prompt is required")
	}
	if err := input.validateOptions(edit); err != nil {
		return err
	}
	if input.N != nil && (*input.N < minImageN || *input.N > maxImageN) {
		return fmt.Errorf("n must be between %d and %d", minImageN, maxImageN)
	}
	if edit {
		if input.Style != nil {
			return errors.New("style is not supported by edit_image; use generate_image")
		}
		images := input.imageValues()
		if len(images) < 1 || len(images) > maxInboundImages {
			return fmt.Errorf("images must contain 1–%d base64 or data URL images", maxInboundImages)
		}
		if input.Mask != nil && strings.TrimSpace(*input.Mask) == "" {
			return errors.New("mask must be a non-empty base64 or data URL image")
		}
		return nil
	}
	if input.Images != nil {
		return errors.New("images is not supported by generate_image; use edit_image")
	}
	if input.Mask != nil {
		return errors.New("mask is not supported by generate_image; use edit_image")
	}
	if input.Style != nil && strings.TrimSpace(*input.Style) == "" {
		return errors.New("style must not be empty")
	}
	return nil
}

// normalizeImageInput trims optional enum-like hints. Prompt text is preserved
// verbatim; only whitespace-only values become absent.
func normalizeImageInput(input *imageInput) {
	if input == nil {
		return
	}
	input.Model = strings.TrimSpace(input.Model)
	input.Task = strings.ToUpper(strings.TrimSpace(input.Task))
	input.Size = strings.TrimSpace(input.Size)
	input.Quality = strings.TrimSpace(input.Quality)
	input.Background = strings.TrimSpace(input.Background)
	input.OutputFormat = strings.TrimSpace(input.OutputFormat)
	input.AspectRatio = strings.TrimSpace(input.AspectRatio)
	input.ResponseFormat = strings.TrimSpace(input.ResponseFormat)
	if input.Style != nil {
		value := strings.TrimSpace(*input.Style)
		input.Style = &value
	}
}
