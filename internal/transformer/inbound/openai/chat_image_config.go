package openai

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// captureGeminiImageConfig 把客户端的生图档位（image_config.image_size /
// image_config.aspect_ratio，兼容驼峰与顶层写法）记进 TransformerMetadata，键名与
// gemini 出站生图约定一致。只在同时给了 aspect_ratio 或 image_size 时才写，避免给
// 不需要生图的请求平添元数据。
func captureGeminiImageConfig(request *model.InternalLLMRequest, body []byte) {
	if request == nil || len(body) == 0 {
		return
	}
	// 绝大多数 chat 请求没有这个字段：先做一次字节包含判断，避免每个请求都多一次
	// 完整反序列化。
	if !bytes.Contains(body, []byte("image_config")) && !bytes.Contains(body, []byte("image_size")) {
		return
	}
	var envelope struct {
		ImageConfig *struct {
			AspectRatio      string `json:"aspect_ratio"`
			AspectRatioCamel string `json:"aspectRatio"`
			ImageSize        string `json:"image_size"`
			ImageSizeCamel   string `json:"imageSize"`
		} `json:"image_config"`
		AspectRatio string `json:"aspect_ratio"`
		ImageSize   string `json:"image_size"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return
	}
	captured := map[string]string{}
	pick := func(values ...string) string {
		for _, value := range values {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
		return ""
	}
	aspect := pick(envelope.AspectRatio)
	size := pick(envelope.ImageSize)
	if cfg := envelope.ImageConfig; cfg != nil {
		aspect = pick(cfg.AspectRatio, cfg.AspectRatioCamel, aspect)
		size = pick(cfg.ImageSize, cfg.ImageSizeCamel, size)
	}
	if aspect != "" {
		captured["aspect_ratio"] = aspect
	}
	if size != "" {
		captured["image_size"] = size
	}
	if len(captured) == 0 {
		return
	}
	encoded, err := json.Marshal(captured)
	if err != nil {
		return
	}
	if request.TransformerMetadata == nil {
		request.TransformerMetadata = map[string]string{}
	}
	request.TransformerMetadata["gemini_image_config"] = string(encoded)
}
