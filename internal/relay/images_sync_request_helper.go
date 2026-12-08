package relay

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// 出站 n 上限（P2-6）。一张图就是一次真实生成，n 决定上游花多少；超过 OpenAI 自己的
// 上限（10）一律 400，绝不把离谱的 n 原样转发出去，也不进计费。
//
// 为什么选「拒收」而不是「静默夹紧」：夹紧会让客户端以为拿到 n 张、实际只出了 10 张，
// 计费与请求两头都对不上；拒收则一句话说清，且与上游自己的 400 语义一致。
const imagesOutboundMaxN = 10

// parseImagesOutboundCount 把请求里的 n 解析成 1..imagesOutboundMaxN 的整数。
// 缺省（nil）= 1；非正整数、非整数（1.5）、非数字（"abc"）与超过上限都返回 error。
func parseImagesOutboundCount(v any) (int, error) {
	if v == nil {
		return 1, nil
	}
	var parsed float64
	switch value := v.(type) {
	case json.Number:
		f, err := value.Float64()
		if err != nil {
			return 0, imagesOutboundCountError()
		}
		parsed = f
	case float64:
		parsed = value
	case float32:
		parsed = float64(value)
	case int:
		parsed = float64(value)
	case int64:
		parsed = float64(value)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			return 0, imagesOutboundCountError()
		}
		parsed = f
	default:
		return 0, imagesOutboundCountError()
	}
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed != math.Trunc(parsed) ||
		parsed < 1 || parsed > float64(imagesOutboundMaxN) {
		return 0, imagesOutboundCountError()
	}
	return int(parsed), nil
}

// imagesOutboundCountError 是回给客户端的 400 文案（ImagesHandler 解析阶段直接转 400）。
func imagesOutboundCountError() error {
	return fmt.Errorf("invalid n: it must be an integer between 1 and %d", imagesOutboundMaxN)
}

// validateImagesJSONCount 校验 JSON 请求里的 n（缺省 = 1）。
func validateImagesJSONCount(payload map[string]any) error {
	if payload == nil {
		return nil
	}
	raw, ok := payload["n"]
	if !ok || raw == nil {
		return nil
	}
	_, err := parseImagesOutboundCount(raw)
	return err
}

// validateImagesMultipartCount 校验 multipart 里的 n 字段（缺省 = 1，内容按字符串给）。
func validateImagesMultipartCount(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	_, err := parseImagesOutboundCount(raw)
	return err
}

// isGrokImagesModel 认出 xAI/Grok 的出图模型（它们没有流式变体、参数集也更小）。
// 原先与 normalizeGrokImagesPayload 一起住在 gemini_images_bridge.go；那段文件已顶到
// 598 行历史上限，请求形状归一（n 上限 + Grok 白名单）统一收到这个文件里。
func isGrokImagesModel(modelName string) bool {
	modelName = strings.ToLower(strings.TrimSpace(modelName))
	return strings.Contains(modelName, "grok-imagine-image") ||
		strings.Contains(modelName, "grok-2-image")
}

// normalizeGrokImagesPayload trims the inbound Images payload down to the small
// set of fields the xAI/Grok image endpoint accepts. Grok image generation has
// no streaming variant, so the upstream "stream" field is intentionally dropped
// here. Callers that track a separate local stream flag must force it to false
// alongside this call (see imagesAttempt); otherwise a client request with
// stream=true would route into the SSE path while the upstream replies with
// application/json, failing with a non-SSE content-type error.
//
// P2-7：尺寸/比例/画质这一族是 xAI 真支持的出图参数，必须原样保留——旧白名单只留
// model/prompt/n/response_format，客户端写 size / aspect_ratio / quality 会被静默
// 丢掉，出图尺寸就悄悄退回上游默认。其余字段（stream、user 等 OpenAI 专属开关）仍
// 不转，避免把上游不认识的键塞过去换 400。
func normalizeGrokImagesPayload(payload map[string]any) map[string]any {
	normalized := make(map[string]any, 9)
	for _, key := range []string{
		"model", "prompt", "n", "response_format",
		"size", "aspect_ratio", "aspectRatio", "resolution", "quality",
	} {
		if value, ok := payload[key]; ok {
			normalized[key] = value
		}
	}
	return normalized
}
