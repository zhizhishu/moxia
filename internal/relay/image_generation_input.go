package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"sort"
	"strconv"
	"strings"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// Only the image-generation bridge reads these inputs. Ordinary chat and
// Responses requests retain their original multi-part content and wire shape.
func (ra *relayAttempt) imageEditSources(ctx context.Context) ([]*transformerModel.GeminiPart, error) {
	if ra == nil || ra.internalRequest == nil {
		return nil, nil
	}
	sources := make([]any, 0, 2)
	for _, msg := range ra.internalRequest.Messages {
		if !strings.EqualFold(strings.TrimSpace(msg.Role), "user") {
			continue
		}
		for _, part := range msg.Content.MultipleContent {
			if !strings.EqualFold(part.Type, "image_url") && !strings.EqualFold(part.Type, "input_image") {
				continue
			}
			if part.ImageURL == nil || strings.TrimSpace(part.ImageURL.URL) == "" {
				return nil, errors.New("image generation reference image is missing image_url")
			}
			if len(sources) >= 16 {
				return nil, errors.New("image generation accepts a maximum of 16 reference images")
			}
			source := strings.TrimSpace(part.ImageURL.URL)
			if strings.HasPrefix(source, "https://") || strings.HasPrefix(source, "http://") {
				// Use the existing public-only image client, not the upstream
				// channel proxy. Its dialer checks redirects against SSRF.
				downloaded, err := ra.downloadImageToBase64DataURL(ctx, source)
				if err != nil {
					return nil, fmt.Errorf("could not load image generation reference: %s", err.Error())
				}
				source = downloaded
			}
			sources = append(sources, source)
		}
	}
	if len(sources) == 0 {
		return nil, nil
	}
	// Reuse the exact Images edits data-URL parser and Gemini inlineData type.
	parts, err := geminiImageEditJSONParts(map[string]any{"images": sources})
	if err != nil {
		return nil, err
	}
	var totalBytes int
	for _, part := range parts {
		decoded, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
		if err != nil {
			return nil, fmt.Errorf("invalid reference image bytes: %w", err)
		}
		totalBytes += len(decoded)
		if totalBytes > maxDownloadedImageBytes {
			return nil, errors.New("image generation reference images exceed 32 MiB in total")
		}
	}
	return parts, nil
}

// OpenAI Images edits expects multipart image files, unlike generations.
// Reusing the same inbound image parts avoids creating a second parser.
func openAIImageEditMultipart(payload map[string]any, parts []*transformerModel.GeminiPart) ([]byte, string, error) {
	if len(parts) == 0 {
		return nil, "", errors.New("image edit needs at least one reference image")
	}
	if payload["input_image_mask"] != nil || payload["mask"] != nil {
		return nil, "", errors.New("image generation input_image_mask requires a separately supported mask upload")
	}
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for _, key := range []string{"model", "prompt"} {
		if value := strings.TrimSpace(stringFromPayload(payload, key)); value != "" {
			if err := writer.WriteField(key, value); err != nil {
				return nil, "", err
			}
		}
	}
	keys := make([]string, 0, len(payload))
	for key := range payload {
		if key == "model" || key == "prompt" || key == "stream" || key == "input_image_mask" || key == "mask" || key == "image" || key == "images" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if payload[key] == nil {
			continue
		}
		var value string
		switch v := payload[key].(type) {
		case map[string]any, []any:
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, "", err
			}
			value = string(raw)
		default:
			value = fmt.Sprint(v)
		}
		if err := writer.WriteField(key, value); err != nil {
			return nil, "", err
		}
	}
	formKey := "image"
	if len(parts) > 1 {
		formKey = "image[]"
	}
	for idx, part := range parts {
		mimeType := strings.TrimSpace(part.InlineData.MimeType)
		ext := "png"
		switch mimeType {
		case "image/jpeg":
			ext = "jpg"
		case "image/webp":
			ext = "webp"
		case "image/gif":
			ext = "gif"
		case "image/avif":
			ext = "avif"
		}
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", fmt.Sprintf("form-data; name=%q; filename=%q", formKey, fmt.Sprintf("reference-%d.%s", idx+1, ext)))
		header.Set("Content-Type", mimeType)
		dst, err := writer.CreatePart(header)
		if err != nil {
			return nil, "", err
		}
		raw, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
		if err != nil {
			return nil, "", err
		}
		if _, err := dst.Write(raw); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

func appendGeminiImageConfigFromMetadata(payload map[string]any, req *transformerModel.InternalLLMRequest) {
	if req == nil || req.TransformerMetadata == nil {
		return
	}
	raw := strings.TrimSpace(req.TransformerMetadata["gemini_image_config"])
	if raw == "" {
		return
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(raw), &config); err == nil && len(config) > 0 {
		payload["image_config"] = config
	}
}

func imagesGenerationPayloadFromInternalRequest(req *transformerModel.InternalLLMRequest) (map[string]any, string, error) {
	if req == nil {
		return nil, "", errors.New("request is nil")
	}
	prompt := imagePromptFromMessages(req.Messages)
	if strings.TrimSpace(prompt) == "" {
		return nil, "", errors.New("image generation prompt is required")
	}

	payload := map[string]any{
		"prompt": prompt,
	}
	if req.User != nil && strings.TrimSpace(*req.User) != "" {
		payload["user"] = *req.User
	}
	if req.N != nil {
		if *req.N < 1 || *req.N > maxImageGenerationN {
			return nil, "", errors.New("image count n must be between 1 and 10")
		}
		payload["n"] = *req.N
	}
	if req.SafetyIdentifier != nil {
		payload["safety_identifier"] = *req.SafetyIdentifier
	}

	tool := firstImageGenerationTool(req.Tools)
	outputFormat := ""
	if tool != nil {
		if value := strings.TrimSpace(tool.Background); value != "" {
			payload["background"] = value
		}
		if value := strings.TrimSpace(tool.InputFidelity); value != "" {
			payload["input_fidelity"] = value
		}
		if len(tool.InputImageMask) > 0 {
			payload["input_image_mask"] = tool.InputImageMask
		}
		if value := strings.TrimSpace(tool.Moderation); value != "" {
			payload["moderation"] = value
		}
		if tool.OutputCompression != nil {
			payload["output_compression"] = *tool.OutputCompression
		}
		if value := strings.TrimSpace(tool.OutputFormat); value != "" {
			payload["output_format"] = value
			outputFormat = value
		}
		if tool.PartialImages != nil {
			payload["partial_images"] = *tool.PartialImages
		}
		if value := strings.TrimSpace(tool.Quality); value != "" {
			payload["quality"] = value
		}
		if value := strings.TrimSpace(tool.Size); value != "" {
			payload["size"] = value
		}
		if tool.Watermark {
			payload["watermark"] = tool.Watermark
		}
	}
	if isGPTImageTarget(req.Model) {
		if err := applyGPTImageBridgeOptions(req, payload); err != nil {
			return nil, "", err
		}
		outputFormat = stringFromPayload(payload, "output_format")
	}
	if outputFormat == "" {
		outputFormat = "png"
	}
	if isAgnesImagesModel(req.Model) {
		// Emit Agnes-shaped bodies for the chat/responses→images bridge too:
		// nest response_format/image under extra_body. No-op for non-Agnes and
		// when neither field is present, so non-Agnes output stays byte-identical.
		normalizeAgnesImagesPayload(payload)
	}
	return payload, outputFormat, nil
}

func firstImageGenerationTool(tools []transformerModel.Tool) *transformerModel.ImageGeneration {
	for _, tool := range tools {
		if tool.ImageGeneration != nil {
			return tool.ImageGeneration
		}
		if strings.EqualFold(strings.TrimSpace(tool.Type), "image_generation") {
			return &transformerModel.ImageGeneration{}
		}
	}
	return nil
}

func imagePromptFromMessages(messages []transformerModel.Message) string {
	var parts []string
	for _, msg := range messages {
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		if role == "assistant" || role == "tool" || role == "function" || role == "system" || role == "developer" {
			continue
		}
		if msg.Content.Content != nil {
			if text := strings.TrimSpace(*msg.Content.Content); text != "" {
				parts = append(parts, text)
			}
		}
		for _, part := range msg.Content.MultipleContent {
			partType := strings.ToLower(strings.TrimSpace(part.Type))
			if (partType == "text" || partType == "input_text" || partType == "") && part.Text != nil {
				if text := strings.TrimSpace(*part.Text); text != "" {
					parts = append(parts, text)
				}
			}
		}
	}
	return strings.Join(parts, "\n")
}

func isGPTImageTarget(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	return strings.HasPrefix(name[strings.LastIndex(name, "/")+1:], "gpt-image-")
}

// RawRequest is used only for the image option fields that the Chat and
// Responses input structs cannot represent. Never copy the full client body.
func applyGPTImageBridgeOptions(req *transformerModel.InternalLLMRequest, payload map[string]any) error {
	type options struct {
		Complexity string `json:"complexity"`
		FrameCount *int   `json:"frame_count"`
		FrameMS    *int   `json:"frame_duration_ms"`
	}
	var top struct {
		options
		N                *int    `json:"n"`
		SafetyIdentifier *string `json:"safety_identifier"`
		Tools            []struct {
			options
			Type   string   `json:"type"`
			Nested *options `json:"image_generation"`
		} `json:"tools"`
	}
	if len(req.RawRequest) > 0 {
		if err := json.Unmarshal(req.RawRequest, &top); err != nil {
			return fmt.Errorf("invalid GPT Image options: %w", err)
		}
	}
	if top.N != nil {
		if *top.N < 1 || *top.N > maxImageGenerationN {
			return errors.New("image count n must be between 1 and 10")
		}
		payload["n"] = *top.N
	}
	if top.SafetyIdentifier != nil {
		payload["safety_identifier"] = *top.SafetyIdentifier
	}
	settings := top.options
	for _, tool := range top.Tools {
		if tool.Type == "image_generation" {
			settings = tool.options
			if tool.Nested != nil {
				settings = *tool.Nested
			}
			break
		}
	}
	if settings.Complexity != "" {
		payload["complexity"] = settings.Complexity
	}
	if settings.FrameCount != nil {
		payload["frame_count"] = *settings.FrameCount
	}
	if settings.FrameMS != nil {
		payload["frame_duration_ms"] = *settings.FrameMS
	}
	return validateGPTImageOptions(payload)
}

func validateGPTImageOptions(p map[string]any) error {
	format := strings.ToLower(stringFromPayload(p, "output_format"))
	if (format == "jpeg" || format == "jpg") && strings.EqualFold(stringFromPayload(p, "background"), "transparent") {
		return errors.New("transparent background is not supported with JPEG")
	}
	for _, key := range []string{"frame_count", "frame_duration_ms"} {
		value, ok := p[key]
		if !ok {
			continue
		}
		if format != "gif" {
			return fmt.Errorf("%s requires GIF output", key)
		}
		n, err := strconv.Atoi(fmt.Sprint(value))
		if err != nil || (key == "frame_count" && (n < 2 || n > 16)) || (key == "frame_duration_ms" && n < 20) {
			return fmt.Errorf("invalid %s: frame_count must be 2–16 and frame_duration_ms at least 20", key)
		}
	}
	if size := strings.ToLower(stringFromPayload(p, "size")); size != "" && size != "auto" {
		w, h, ok := strings.Cut(size, "x")
		width, errW := strconv.Atoi(w)
		height, errH := strconv.Atoi(h)
		if !ok || errW != nil || errH != nil || min(width, height) < 16 || max(width, height) > 3840 || min(width, height) > 2160 || width%16 != 0 || height%16 != 0 {
			return errors.New("size must have sides divisible by 16, up to 3840x2160 or its portrait equivalent")
		}
	}
	return nil
}
