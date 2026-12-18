package gemini

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/imageprobe"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

// geminiPartsFromMultipleContent converts an OpenAI-style multimodal content
// array into Gemini parts. It is shared by the user and assistant branches so
// images/files round-trip in multi-turn (e.g. image-generation) histories.
//
//   - text         -> text part
//   - image_url    -> inlineData for base64 data URLs, otherwise fileData with
//     the remote http(s) URI (symmetric with the inbound fileData->image_url path)
//   - input_audio  -> inlineData
//   - file         -> inlineData for base64 data URLs; remote File.FileURL or
//     provider File.FileID fall back to fileData, using File.MediaType as the
//     mime hint when the data URL does not carry one
func geminiPartsFromMultipleContent(parts []model.MessageContentPart) []*model.GeminiPart {
	out := make([]*model.GeminiPart, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text != nil {
				out = append(out, &model.GeminiPart{
					Text: *part.Text,
				})
			}
		case "image_url":
			if part.ImageURL == nil || part.ImageURL.URL == "" {
				continue
			}
			// get mime type from url extension
			dataurl := xurl.ParseDataURL(part.ImageURL.URL)
			if dataurl != nil && dataurl.IsBase64 {
				out = append(out, &model.GeminiPart{
					InlineData: &model.GeminiBlob{
						MimeType: dataurl.MediaType,
						Data:     dataurl.Data,
					},
				})
			} else {
				// Remote http(s) image URL: reference it via fileData instead of
				// dropping it (symmetric with inbound fileData -> image_url).
				// Infer mimeType from the URL extension; Gemini wants it set and
				// some upstreams reject fileData with an empty mimeType.
				out = append(out, &model.GeminiPart{
					FileData: &model.GeminiFileData{
						MimeType: mimeFromURL(part.ImageURL.URL),
						FileURI:  part.ImageURL.URL,
					},
				})
			}
		case "input_audio":
			if part.Audio != nil {
				out = append(out, &model.GeminiPart{
					InlineData: &model.GeminiBlob{
						MimeType: audioTypeToMimeType(part.Audio.Format),
						Data:     part.Audio.Data,
					},
				})
			}
		case "file":
			if part.File == nil {
				continue
			}
			dataurl := xurl.ParseDataURL(part.File.FileData)
			if dataurl != nil && dataurl.IsBase64 {
				// File.MediaType is the document's ORIGINAL media type, so it wins over the
				// data URL: ParseDataURL splits the header on ";", which drops media-type
				// parameters ("text/plain;charset=utf-8" parses as "text/plain") and
				// defaults a missing type to RFC 2397 "text/plain".
				mimeType := strings.TrimSpace(part.File.MediaType)
				if mimeType == "" {
					mimeType = dataurl.MediaType
				}
				out = append(out, &model.GeminiPart{
					InlineData: &model.GeminiBlob{
						MimeType: mimeType,
						Data:     dataurl.Data,
					},
				})
			} else if uri := part.File.FileURL; uri != "" {
				// Remote document URL -> fileData reference. Prefer an explicit
				// File.MediaType; otherwise infer it from the URL extension so the
				// fileData mimeType is not left empty.
				mimeType := part.File.MediaType
				if mimeType == "" {
					mimeType = mimeFromURL(uri)
				}
				out = append(out, &model.GeminiPart{
					FileData: &model.GeminiFileData{
						MimeType: mimeType,
						FileURI:  uri,
					},
				})
			} else if id := part.File.FileID; id != "" {
				// Provider-side file id -> fileData reference.
				out = append(out, &model.GeminiPart{
					FileData: &model.GeminiFileData{
						MimeType: part.File.MediaType,
						FileURI:  id,
					},
				})
			}
		}
	}
	return out
}

func geminiResponseModality(modality string) string {
	switch strings.ToLower(strings.TrimSpace(modality)) {
	case "text":
		return "TEXT"
	case "image":
		return "IMAGE"
	default:
		return strings.ToUpper(strings.TrimSpace(modality))
	}
}

func geminiImageConfigFromRequest(request *model.InternalLLMRequest) *model.GeminiImageConfig {
	if request != nil && request.RawAPIFormat == model.APIFormatGeminiContents {
		var native model.GeminiImageConfig
		if raw := request.TransformerMetadata["gemini_native_image_config"]; raw != "" && json.Unmarshal([]byte(raw), &native) == nil {
			return &native
		}
	}
	if request == nil || !request.IsImageGenerationRequest() {
		return nil
	}
	cfg := &model.GeminiImageConfig{}
	// 客户端显式 image_config 优先；image_generation 工具参数只在未给时补位。
	// 决策：未给图像档位时由上游决定，不注入 1K/2K/4K 默认档；只有宽高比
	// 也不补 image_size，避免改变既有 chat 请求的行为。
	if explicit := geminiImageConfigFromMetadata(request); explicit != nil {
		cfg.AspectRatio = explicit.AspectRatio
		cfg.ImageSize = explicit.ImageSize
	}
	if tool := firstGeminiImageGenerationTool(request.Tools); tool != nil {
		if cfg.AspectRatio == "" {
			cfg.AspectRatio = geminiAspectRatioFromSize(tool.Size)
		}
		if cfg.AspectRatio == "" {
			cfg.AspectRatio = model.GeminiAspectRatioFromPixelSize(tool.Size)
		}
		// 像素 size 先于 quality：quality=auto 不能把明确的 2048x2048 压回 1K。
		if cfg.ImageSize == "" {
			cfg.ImageSize = model.GeminiImageSizeFromPixelSize(tool.Size)
		}
		if cfg.ImageSize == "" {
			cfg.ImageSize = geminiImageSizeFromQuality(tool.Quality)
		}
	}
	if cfg.AspectRatio == "" && cfg.ImageSize == "" {
		return nil
	}
	return cfg
}

// geminiImageConfigFromMetadata 读入站记下的 image_config（见 openai 入站
// captureGeminiImageConfig）。键名是 snake_case，值按 NormalizeGeminiImageSize 归一。
func geminiImageConfigFromMetadata(request *model.InternalLLMRequest) *model.GeminiImageConfig {
	if request == nil || request.TransformerMetadata == nil {
		return nil
	}
	raw, ok := request.TransformerMetadata["gemini_image_config"]
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	var parsed struct {
		AspectRatio string `json:"aspect_ratio"`
		ImageSize   string `json:"image_size"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil
	}
	cfg := &model.GeminiImageConfig{
		AspectRatio: geminiValidAspectRatio(parsed.AspectRatio),
		ImageSize:   model.NormalizeGeminiImageSize(parsed.ImageSize),
	}
	if cfg.AspectRatio == "" && cfg.ImageSize == "" {
		return nil
	}
	return cfg
}

func firstGeminiImageGenerationTool(tools []model.Tool) *model.ImageGeneration {
	for _, tool := range tools {
		if tool.ImageGeneration != nil {
			return tool.ImageGeneration
		}
		if strings.EqualFold(strings.TrimSpace(tool.Type), "image_generation") {
			return &model.ImageGeneration{}
		}
	}
	return nil
}

func geminiAspectRatioFromSize(size string) string {
	size = strings.TrimSpace(size)
	if size == "" {
		return ""
	}
	if strings.Contains(size, ":") {
		return size
	}
	switch size {
	case "256x256", "512x512", "1024x1024":
		return "1:1"
	case "1536x1024":
		return "3:2"
	case "1024x1536":
		return "2:3"
	case "1024x1792":
		return "9:16"
	case "1792x1024":
		return "16:9"
	default:
		return ""
	}
}

// geminiImageSizeFromQuality 见 model.NormalizeGeminiImageSize：档位归一化只留一份，
// 这里不再各自维护 1K/2K/4K 的字符串表。
func geminiImageSizeFromQuality(quality string) string {
	return model.NormalizeGeminiImageSize(quality)
}

func convertLLMToolResultToGeminiContent(msg *model.Message, toolCallNamesByID map[string]string) *model.GeminiContent {
	content := &model.GeminiContent{
		Role: "user", // Function responses come from user role in Gemini
	}

	var responseData map[string]any
	if msg.Content.Content != nil {
		_ = json.Unmarshal([]byte(*msg.Content.Content), &responseData)
	}

	if responseData == nil {
		responseData = map[string]any{"result": lo.FromPtrOr(msg.Content.Content, "")}
	}

	name := lo.FromPtrOr(msg.ToolCallName, "")
	if name == "" && msg.ToolCallID != nil {
		name = toolCallNamesByID[*msg.ToolCallID]
	}
	if name == "" {
		name = lo.FromPtrOr(msg.ToolCallID, "")
	}

	fp := &model.GeminiFunctionResponse{
		ID:       lo.FromPtrOr(msg.ToolCallID, ""),
		Name:     name,
		Response: responseData,
	}

	content.Parts = []*model.GeminiPart{
		{FunctionResponse: fp},
	}

	return content
}

func geminiResponseToolCallID(upstreamID, name string, index int) string {
	if upstreamID != "" {
		return upstreamID
	}
	return fmt.Sprintf("call_%s_%d", name, index)
}

// geminiInlineDataContentPart 把一处 inlineData 包成内部图片内容项（data URL 形状不变，
// 只是把"哪些该交付"的判断挪到了调用点）。
func geminiInlineDataContentPart(blob model.GeminiBlob) model.MessageContentPart {
	return model.MessageContentPart{
		Type: "image_url",
		ImageURL: &model.ImageURL{
			URL: fmt.Sprintf("data:%s;base64,%s", blob.MimeType, blob.Data),
		},
	}
}

// largestGeminiImageBlob 取像素面积最大的一张（认不出格式时比数据量），与出图桥判定一致。
func largestGeminiImageBlob(blobs []model.GeminiBlob) *model.GeminiBlob {
	var best *model.GeminiBlob
	bestArea, bestLen := 0, 0
	for i := range blobs {
		area := imageprobe.PixelAreaFromBase64(blobs[i].Data)
		size := len(blobs[i].Data)
		if best == nil || area > bestArea || (area == bestArea && size > bestLen) {
			best = &blobs[i]
			bestArea, bestLen = area, size
		}
	}
	return best
}

// geminiValidAspectRatio 只接受 "16:9" 这种形状。客户端把字段写错时宁可忽略
// （退回工具参数或上游默认档），也不要原样发给上游换来一个 400。
func geminiValidAspectRatio(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	parts := strings.Split(value, ":")
	if len(parts) != 2 {
		return ""
	}
	for _, side := range parts {
		if side == "" {
			return ""
		}
		for _, r := range side {
			if r < '0' || r > '9' {
				return ""
			}
		}
	}
	return value
}
