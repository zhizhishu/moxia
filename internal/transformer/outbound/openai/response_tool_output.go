package openai

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Responses `function_call_output.output` is not text-only: it accepts the same
// input content parts as a user message (input_text / input_image / input_file), and
// a tool that returns an image (screenshot, chart) or a document must keep them.
// Dropping everything but text silently truncates the tool result the upstream
// reasons about.
//
// ConvertToolOutputContentItems rebuilds an internal tool-result content array onto
// Responses function_call_output content parts: text -> input_text, image_url ->
// input_image, file -> input_file (reusing convertFileToInputFile). It is exported
// so every Responses writer that rebuilds a tool result shares these mappings.
//
// Reference: CLIProxyAPI codex/openai/chat-completions/codex_openai_request.go
// setToolCallOutputContentDoc / toolOutputContentPart / codexInputFilePart.
//
// Unsupported part types are skipped, exactly as the earlier text-only loop did. A
// file part is kept only when it names a usable document (file id, inline data or
// url); a filename alone does not resolve to a document for the upstream, so such a
// part is dropped here rather than sent as an empty input_file. The generic
// convertFileToInputFile keeps its own filename-only behaviour for message turns.
func ConvertToolOutputContentItems(parts []model.MessageContentPart) []ResponsesItem {
	if len(parts) == 0 {
		return nil
	}
	items := make([]ResponsesItem, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text != nil {
				items = append(items, ResponsesItem{
					Type: "input_text",
					Text: part.Text,
				})
			}
		case "image_url":
			if part.ImageURL != nil && strings.TrimSpace(part.ImageURL.URL) != "" {
				imageURL := part.ImageURL.URL
				var detail *string
				if part.ImageURL.Detail != nil && strings.TrimSpace(*part.ImageURL.Detail) != "" {
					detail = part.ImageURL.Detail
				}
				items = append(items, ResponsesItem{
					Type:     "input_image",
					ImageURL: &imageURL,
					Detail:   detail,
				})
			}
		case "file":
			if !toolOutputFilePartIsUsable(part.File) {
				continue
			}
			sanitized := part
			fileCopy := *part.File
			if strings.TrimSpace(fileCopy.FileID) == "" {
				fileCopy.FileID = ""
			}
			if strings.TrimSpace(fileCopy.FileData) == "" {
				fileCopy.FileData = ""
			}
			if strings.TrimSpace(fileCopy.FileURL) == "" {
				fileCopy.FileURL = ""
			}
			sanitized.File = &fileCopy
			if fileItem := convertFileToInputFile(sanitized); fileItem != nil {
				items = append(items, *fileItem)
			}
		}
	}
	return items
}

// toolOutputFilePartIsUsable reports whether a tool-result file part resolves to a
// real document: a provider file id, inline base64 data or a remote url. A
// filename-only part (or one whose references are blank) is not addressable by a
// Responses upstream.
func toolOutputFilePartIsUsable(file *model.File) bool {
	if file == nil {
		return false
	}
	return strings.TrimSpace(file.FileID) != "" ||
		strings.TrimSpace(file.FileData) != "" ||
		strings.TrimSpace(file.FileURL) != ""
}
