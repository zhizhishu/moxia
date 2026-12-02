package anthropic

import (
	"fmt"

	"github.com/samber/lo"
	"github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/utils/tokenizer"
)

func convertToolResultContent(content *MessageContent, modelName string, inputToken *int64) model.MessageContent {
	if content == nil {
		return model.MessageContent{Content: lo.ToPtr("")}
	}

	if content.Content != nil {
		if inputToken != nil && *content.Content != "" {
			*inputToken += int64(tokenizer.CountTokens(*content.Content, modelName))
		}
		return model.MessageContent{Content: content.Content}
	}

	if len(content.MultipleContent) == 0 {
		return model.MessageContent{Content: lo.ToPtr("")}
	}

	parts := make([]model.MessageContentPart, 0, len(content.MultipleContent))
	for _, contentBlock := range content.MultipleContent {
		switch contentBlock.Type {
		case "text":
			text := contentBlock.Text
			if text == nil {
				text = lo.ToPtr("")
			}
			parts = append(parts, model.MessageContentPart{
				Type: "text",
				Text: text,
			})
			if inputToken != nil && *text != "" {
				*inputToken += int64(tokenizer.CountTokens(*text, modelName))
			}
		case "image":
			if contentBlock.Source == nil {
				continue
			}
			imageURL := contentBlock.Source.URL
			if contentBlock.Source.Type == "base64" {
				imageURL = fmt.Sprintf("data:%s;base64,%s", contentBlock.Source.MediaType, contentBlock.Source.Data)
			}
			if imageURL == "" {
				continue
			}
			parts = append(parts, model.MessageContentPart{
				Type: "image_url",
				ImageURL: &model.ImageURL{
					URL: imageURL,
				},
			})
		case "document":
			if docPart := convertDocumentBlockToPart(contentBlock.Source, contentBlock.CacheControl); docPart != nil {
				parts = append(parts, *docPart)
			}
		}
	}

	if len(parts) == 0 {
		return model.MessageContent{Content: lo.ToPtr("")}
	}
	return model.MessageContent{MultipleContent: parts}
}

// convertDocumentBlockToPart maps an Anthropic `document` block source to the
// internal "file" content part. It preserves base64 data + media type, remote
// URL, or a provider file id so the document can be faithfully rebuilt by the
// outbound transformers. Returns nil when the source carries nothing usable.
func convertDocumentBlockToPart(source *ImageSource, cacheControl *CacheControl) *model.MessageContentPart {
	if source == nil {
		return nil
	}

	file := &model.File{}
	switch source.Type {
	case "base64":
		if source.Data == "" {
			return nil
		}
		mediaType := source.MediaType
		if mediaType == "" {
			// Anthropic base64 document sources require a media type (PDF is the
			// only base64 document type), so default a missing one instead of
			// round-tripping an invalid source.media_type="" upstream.
			mediaType = "application/pdf"
		}
		file.MediaType = mediaType
		file.FileData = fmt.Sprintf("data:%s;base64,%s", mediaType, source.Data)
	case "url":
		if source.URL == "" {
			return nil
		}
		file.FileURL = source.URL
		file.MediaType = source.MediaType
	case "file":
		if source.FileID == "" {
			return nil
		}
		file.FileID = source.FileID
		file.MediaType = source.MediaType
	default:
		// Tolerate sources that omit an explicit type but carry data/url/id.
		switch {
		case source.Data != "":
			file.MediaType = source.MediaType
			if source.MediaType != "" {
				file.FileData = fmt.Sprintf("data:%s;base64,%s", source.MediaType, source.Data)
			} else {
				file.FileData = source.Data
			}
		case source.URL != "":
			file.FileURL = source.URL
			file.MediaType = source.MediaType
		case source.FileID != "":
			file.FileID = source.FileID
			file.MediaType = source.MediaType
		default:
			return nil
		}
	}

	return &model.MessageContentPart{
		Type:         "file",
		File:         file,
		CacheControl: convertToLLMCacheControl(cacheControl),
	}
}
