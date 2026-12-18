package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/helper"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	outGemini "github.com/zhizhishu/moxia/internal/transformer/outbound/gemini"
	"github.com/zhizhishu/moxia/internal/utils/imageprobe"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

type geminiImagePredictRequest struct {
	Instances  []geminiImageInstance `json:"instances"`
	Parameters geminiImageParameters `json:"parameters,omitempty"`
}

type geminiImageInstance struct {
	Prompt string `json:"prompt"`
}

type geminiImageParameters struct {
	SampleCount      int    `json:"sampleCount,omitempty"`
	AspectRatio      string `json:"aspectRatio,omitempty"`
	PersonGeneration string `json:"personGeneration,omitempty"`
	ImageSize        string `json:"imageSize,omitempty"`
}

type geminiImagePredictResponse struct {
	Predictions []geminiImagePrediction `json:"predictions"`
}

type geminiImagePrediction struct {
	MimeType           string `json:"mimeType"`
	BytesBase64Encoded string `json:"bytesBase64Encoded"`
	RaiFilteredReason  string `json:"raiFilteredReason,omitempty"`
}

// The caller owns the gate ticket until a real send; only delivered output commits an attempt.
func geminiImagesAttempt(
	ctx context.Context,
	endpoint string,
	c *gin.Context,
	isMultipart bool,
	bc *bodycache.BodyCache,
	boundary string,
	jsonPayload map[string]any,
	stream bool,
	channel *dbmodel.Channel,
	channelKey string,
	metrics *imagesRelayMetrics,
	actualModel string,
	gateTicket *balancer.GateAdmission,
) (statusCode int, written bool, usage *imagesUsage, upstreamCT string, err error) {
	if endpoint != "/images/generations" && endpoint != "/images/edits" {
		return 0, false, nil, "", fmt.Errorf("unsupported Gemini images endpoint %s", endpoint)
	}
	if isMultipart && endpoint == "/images/generations" {
		return 0, false, nil, "", errors.New("gemini image bridge currently supports JSON image requests only")
	}
	if jsonPayload == nil && !isMultipart {
		return 0, false, nil, "", errors.New("nil json payload")
	}
	if stream {
		return 0, false, nil, "", errors.New("gemini image bridge does not support streaming Images responses")
	}

	modelName := strings.TrimSpace(actualModel)
	var imageParts []*transformerModel.GeminiPart
	if endpoint == "/images/edits" {
		var parseErr error
		jsonPayload, imageParts, parseErr = geminiImageEditInputs(isMultipart, bc, boundary, jsonPayload, modelName)
		if parseErr != nil {
			return geminiImageBadRequest(c, parseErr)
		}
	}
	prompt := strings.TrimSpace(stringFromPayload(jsonPayload, "prompt"))

	if modelName == "" {
		modelName = strings.TrimSpace(stringFromPayload(jsonPayload, "model"))
	}
	if modelName == "" {
		return 0, false, nil, "", errors.New("image generation model is required")
	}

	body, targetURL, err := geminiImageRequestBodyAndURLWithInput(channel.GetBaseUrl(), modelName, channelKey, jsonPayload, prompt, imageParts)
	if err != nil {
		var invalid geminiInputError
		if errors.As(err, &invalid) {
			return geminiImageBadRequest(c, invalid)
		}
		return 0, false, nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to create gemini image request: %w", err)
	}
	// 真实出站请求体快照（开关关闭时不读 body）。渠道 key 在 URL 查询串里，不在 body 里。
	if err := captureOutboundJSONBody(req, metrics.bodyLog()); err != nil {
		return 0, false, nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for _, h := range channel.CustomHeader {
		req.Header.Set(h.HeaderKey, h.HeaderValue)
	}
	// Own request (no copyHeadersToUpstream): apply the unified non-CLI UA here too.
	setHeaderIfMissing(req.Header, "User-Agent", genericUAForChannel(channel))

	httpClient, err := helper.ChannelHttpClient(channel)
	if err != nil {
		return 0, false, nil, "", err
	}
	// 字节出门口：endpoint/入参校验、prompt/model 提取、body 与 target URL 拼接、请求构造、
	// 出站快照、头与 UA、HTTP client 全部成功了，下面只会走到真实 Do。在此之前任何一步
	// 本地失败（包括渠道 base_url/key 配错）都是零字节出门，票留给调用方 Release 退还。
	sealGateAdmissionBeforeSend(gateTicket, req)
	debugCall := debugBegin(req)
	respUp, err := httpClient.Do(req)
	debugCall.end(req, respUp, err)
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to send gemini image request: %w", err)
	}
	defer respUp.Body.Close()

	upstreamCT = respUp.Header.Get("Content-Type")
	if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
		b, _ := readErrorBodyFromResponse(respUp)
		debugCall.errorBody(b)
		return respUp.StatusCode, false, nil, upstreamCT, newUpstreamError(respUp.StatusCode, b)
	}

	imageResp, usage, err := openAIImagesResponseFromGemini(respUp.Body, modelName, jsonPayload)
	if err != nil {
		return respUp.StatusCode, false, nil, upstreamCT, err
	}
	if metrics != nil {
		metrics.SetFirstTokenTime(time.Now())
	}
	c.Header("Content-Type", "application/json")
	c.Status(http.StatusOK)
	if err := json.NewEncoder(c.Writer).Encode(imageResp); err != nil {
		return respUp.StatusCode, c.Writer.Written(), usage, upstreamCT, err
	}
	if metrics != nil {
		// 一张 data[] 项就是一张真的交付出去的图（P2-6 按实际交付计费）。
		billable := 0
		for _, datum := range imageResp.Data {
			if !strings.EqualFold(datum.Role, "PREVIEW") {
				billable++
			}
		}
		metrics.SetDeliveredImages(billable)
	}
	return respUp.StatusCode, true, usage, upstreamCT, nil
}

func geminiImageRequestBodyAndURL(baseURL, modelName, key string, payload map[string]any, prompt string) ([]byte, string, error) {
	return geminiImageRequestBodyAndURLWithInput(baseURL, modelName, key, payload, prompt, nil)
}

func geminiImageRequestBodyAndURLWithInput(baseURL, modelName, key string, payload map[string]any, prompt string, imageParts []*transformerModel.GeminiPart) ([]byte, string, error) {
	if prompt == "" && !(transformerModel.IsNanoBanana3(modelName) && strings.EqualFold(geminiImageOption(payload, "task"), "UPSCALE") && len(imageParts) > 0) {
		return nil, "", geminiInputError("image generation prompt is required")
	}
	if transformerModel.IsImagenModel(modelName) {
		if cfg := geminiImageConfigFromImagesPayload(payload); cfg != nil && cfg.ImageSize == "8K" {
			return nil, "", geminiInputError("8K is not supported by this model")
		}
		if len(imageParts) != 0 {
			return nil, "", errors.New("Imagen predict cannot accept Gemini image edit parts")
		}
		reqBody := geminiImagePredictRequest{
			Instances: []geminiImageInstance{{Prompt: prompt}},
			Parameters: geminiImageParameters{
				SampleCount:      positiveIntFromPayload(payload, "n", 1),
				AspectRatio:      imagenAspectRatioFromImagePayload(payload),
				PersonGeneration: "allow_adult",
				ImageSize:        imagenImageSizeFromImagesPayload(payload),
			},
		}
		body, err := json.Marshal(reqBody)
		if err != nil {
			return nil, "", fmt.Errorf("failed to marshal gemini imagen request: %w", err)
		}
		targetURL, err := joinGeminiModelMethod(baseURL, modelName, "predict", key)
		return body, targetURL, err
	}

	parts := make([]*transformerModel.GeminiPart, 0, len(imageParts)+1)
	parts = append(parts, imageParts...)
	if prompt != "" && !(transformerModel.IsNanoBanana3(modelName) && strings.EqualFold(geminiImageOption(payload, "task"), "UPSCALE")) {
		parts = append(parts, &transformerModel.GeminiPart{Text: prompt})
	}
	reqBody := transformerModel.GeminiGenerateContentRequest{
		Contents: []*transformerModel.GeminiContent{{
			Role:  "user",
			Parts: parts,
		}},
		GenerationConfig: &transformerModel.GeminiGenerationConfig{
			ResponseModalities: []string{"TEXT", "IMAGE"},
		},
	}
	if n := positiveIntFromPayload(payload, "n", 1); n > 1 {
		reqBody.GenerationConfig.CandidateCount = n
	}
	if cfg := geminiImageConfigFromImagesPayload(payload); cfg != nil {
		reqBody.GenerationConfig.ImageConfig = cfg
	}
	if err := applyGeminiImageControls(&reqBody, modelName, payload); err != nil {
		return nil, "", geminiInputError(err.Error())
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return nil, "", fmt.Errorf("failed to marshal gemini image generateContent request: %w", err)
	}
	targetURL, err := joinGeminiModelMethod(baseURL, modelName, "generateContent", key)
	return body, targetURL, err
}

func joinGeminiModelMethod(baseURL, modelName, method, key string) (string, error) {
	modelPath := strings.TrimSpace(modelName)
	if !strings.Contains(modelPath, "/") {
		modelPath = "models/" + modelPath
	}
	targetURL, err := xurl.JoinGeminiPath(baseURL, fmt.Sprintf("/v1beta/%s:%s", modelPath, method))
	if err != nil {
		return "", fmt.Errorf("failed to build gemini image upstream url: %w", err)
	}
	parsed, err := url.Parse(targetURL)
	if err != nil {
		return "", fmt.Errorf("failed to parse gemini image upstream url: %w", err)
	}
	q := parsed.Query()
	q.Set("key", key)
	parsed.RawQuery = q.Encode()
	return parsed.String(), nil
}

func openAIImagesResponseFromGemini(body io.Reader, modelName string, payload map[string]any) (*imagesGenerationAPIResponse, *imagesUsage, error) {
	if transformerModel.IsImagenModel(modelName) {
		var geminiResp geminiImagePredictResponse
		if err := json.NewDecoder(body).Decode(&geminiResp); err != nil {
			return nil, nil, fmt.Errorf("failed to decode gemini imagen response: %w", err)
		}
		data := make([]imagesGenerationDatum, 0, len(geminiResp.Predictions))
		for _, prediction := range geminiResp.Predictions {
			if strings.TrimSpace(prediction.BytesBase64Encoded) == "" {
				continue
			}
			data = append(data, geminiImageDatum(prediction.MimeType, prediction.BytesBase64Encoded, payload))
		}
		if len(data) == 0 {
			return nil, nil, errors.New("gemini imagen response did not contain image data")
		}
		return &imagesGenerationAPIResponse{Created: time.Now().Unix(), Data: data}, nil, nil
	}

	var geminiResp transformerModel.GeminiGenerateContentResponse
	if err := json.NewDecoder(body).Decode(&geminiResp); err != nil {
		return nil, nil, fmt.Errorf("failed to decode gemini image response: %w", err)
	}
	data := make([]imagesGenerationDatum, 0)
	for _, candidate := range geminiResp.Candidates {
		if candidate == nil || candidate.Content == nil {
			continue
		}
		// Only legacy models fall back to a thought image when no deliverable exists.
		before := len(data)
		var thoughtFallback *transformerModel.GeminiPart
		fbArea, fbLen := 0, 0
		for _, part := range candidate.Content.Parts {
			if part == nil || part.InlineData == nil || strings.TrimSpace(part.InlineData.Data) == "" {
				continue
			}
			if !part.Thought {
				datum := geminiImageDatum(part.InlineData.MimeType, part.InlineData.Data, payload)
				if part.ImageMetadata != nil {
					datum.Role = part.ImageMetadata.Role
					if datum.Role == "" {
						datum.Role = part.ImageMetadata.ReferenceType
					}
				}
				data = append(data, datum)
				continue
			}
			if transformerModel.IsNanoBanana3(modelName) {
				continue
			}
			area := imageprobe.PixelAreaFromBase64(part.InlineData.Data)
			size := len(part.InlineData.Data)
			if thoughtFallback == nil || area > fbArea || (area == fbArea && size > fbLen) {
				thoughtFallback, fbArea, fbLen = part, area, size
			}
		}
		if len(data) == before && thoughtFallback != nil {
			data = append(data, geminiImageDatum(thoughtFallback.InlineData.MimeType, thoughtFallback.InlineData.Data, payload))
		}
	}
	if len(data) == 0 {
		return nil, nil, errors.New("gemini image response did not contain inline image data")
	}
	usage := imagesUsageFromGeminiUsage(geminiResp.UsageMetadata)
	return &imagesGenerationAPIResponse{
		Created: time.Now().Unix(),
		Data:    data,
		Usage:   usage,
	}, usage, nil
}

func geminiImageDatum(mimeType, b64 string, payload map[string]any) imagesGenerationDatum {
	mimeType = strings.TrimSpace(mimeType)
	if mimeType == "" {
		mimeType = imageMediaType(stringFromPayload(payload, "output_format"))
	}
	if strings.EqualFold(strings.TrimSpace(stringFromPayload(payload, "response_format")), "url") {
		return imagesGenerationDatum{MimeType: mimeType, URL: "data:" + mimeType + ";base64," + b64}
	}
	return imagesGenerationDatum{MimeType: mimeType, B64JSON: b64}
}

func imagesUsageFromGeminiUsage(u *transformerModel.GeminiUsageMetadata) *imagesUsage {
	if u == nil {
		return nil
	}
	out := &imagesUsage{PromptTokens: u.PromptTokenCount, CompletionTokens: u.CandidatesTokenCount + u.ThoughtsTokenCount, TotalTokens: u.TotalTokenCount, ThinkingTokens: u.ThoughtsTokenCount}
	out.InputTokens, out.OutputTokens = out.PromptTokens, out.CompletionTokens
	if u.CachedContentTokenCount > 0 {
		out.PromptTokensDetails = &imagesPromptTokensDetails{CachedTokens: u.CachedContentTokenCount}
	}
	for _, d := range u.PromptTokensDetails {
		switch strings.ToUpper(d.Modality) {
		case "TEXT":
			out.InputTextTokens += d.TokenCount
		case "IMAGE":
			out.InputImageTokens += d.TokenCount
		}
	}
	for _, d := range u.CandidatesTokensDetails {
		switch strings.ToUpper(d.Modality) {
		case "TEXT":
			out.OutputTextTokens += d.TokenCount
		case "IMAGE":
			out.OutputImageTokens += d.TokenCount
		}
	}
	for _, d := range u.CacheTokensDetails {
		if strings.EqualFold(d.Modality, "IMAGE") {
			out.CachedImageTokens += d.TokenCount
		}
	}
	return out
}

// geminiImageSizeFromImagesPayload 解析 Gemini generateContent 的分辨率档位。
//
// 顺序按参考实现来（CLIProxyAPI 的 OpenRouter 风格 image_config、new-api 的
// extra_body.google.image_config 与尺寸表）：客户端显式写的 image_size 优先；
// 其次是 OpenAI 的像素 size（2048x2048 → 2K，4096x4096 → 4K）；quality 别名最后兜底。
// 像素 size 排在 quality 前，是因为 Cherry 这类客户端常带 quality=auto，
// 不能让它把明确的 2048x2048 压回 1K。
func geminiImageSizeFromImagesPayload(payload map[string]any) string {
	if size := geminiExplicitImageSizeFromImagesPayload(payload); size != "" {
		return size
	}
	if size := transformerModel.GeminiImageSizeFromPixelSize(stringFromPayload(payload, "size")); size != "" {
		return size
	}
	return geminiImageSizeFromQuality(stringFromPayload(payload, "quality"))
}

// imagenImageSizeFromImagesPayload 给 Imagen predict 用：保持原行为，不按像素推档位，
// Imagen 各型号支持的档位不一致，宁可不发也不替客户端猜。
func imagenImageSizeFromImagesPayload(payload map[string]any) string {
	if size := geminiExplicitImageSizeFromImagesPayload(payload); size != "" {
		return size
	}
	return geminiImageSizeFromQuality(stringFromPayload(payload, "quality"))
}

func geminiExplicitImageSizeFromImagesPayload(payload map[string]any) string {
	if imageConfig := geminiImagesImageConfig(payload); imageConfig != nil {
		for _, key := range []string{"image_size", "imageSize"} {
			if size := transformerModel.NormalizeGeminiImageSize(stringFromPayload(imageConfig, key)); size != "" {
				return size
			}
		}
	}
	for _, key := range []string{"image_size", "imageSize"} {
		if size := transformerModel.NormalizeGeminiImageSize(stringFromPayload(payload, key)); size != "" {
			return size
		}
	}
	return ""
}

// geminiAspectRatioFromImagePayload 给 Gemini generateContent 用：固定表认不出的
// 像素尺寸（1200x900、2048x2048 等）再按最近标准比例归一。
func geminiAspectRatioFromImagePayload(payload map[string]any) string {
	if aspectRatio := geminiExplicitAspectRatioFromImagesPayload(payload); aspectRatio != "" {
		return aspectRatio
	}
	size := stringFromPayload(payload, "size")
	if aspectRatio := geminiAspectRatioFromSize(size); aspectRatio != "" {
		return aspectRatio
	}
	return transformerModel.GeminiAspectRatioFromPixelSize(size)
}

// imagenAspectRatioFromImagePayload 给 Imagen predict 用：只认固定表，保持原行为。
func imagenAspectRatioFromImagePayload(payload map[string]any) string {
	if aspectRatio := geminiExplicitAspectRatioFromImagesPayload(payload); aspectRatio != "" {
		return aspectRatio
	}
	return geminiAspectRatioFromSize(stringFromPayload(payload, "size"))
}

func geminiExplicitAspectRatioFromImagesPayload(payload map[string]any) string {
	for _, fields := range []map[string]any{geminiImagesImageConfig(payload), payload} {
		for _, key := range []string{"aspect_ratio", "aspectRatio"} {
			if aspectRatio := strings.TrimSpace(stringFromPayload(fields, key)); aspectRatio != "" {
				return aspectRatio
			}
		}
	}
	return ""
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

// geminiImageSizeFromQuality 保留给 OpenAI 的 quality 别名；档位归一化统一走
// model.NormalizeGeminiImageSize，避免这里和 chat 出图各养一份映射表。
func geminiImageSizeFromQuality(quality string) string {
	return transformerModel.NormalizeGeminiImageSize(quality)
}

func stringFromPayload(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}
	switch v := payload[key].(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}

func positiveIntFromPayload(payload map[string]any, key string, fallback int) int {
	if payload == nil {
		return fallback
	}
	switch v := payload[key].(type) {
	case float64:
		if v > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	case int64:
		if v > 0 {
			return int(v)
		}
	case json.Number:
		if parsed, err := strconv.Atoi(v.String()); err == nil && parsed > 0 {
			return parsed
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}

// isAgnesImagesModel reports whether the model targets Agnes's image endpoint
// (agnes-image-2.0-flash / agnes-image-2.1-flash). Agnes upstream is an OpenAI
// /v1/images/generations variant that requires "response_format" and "image" to
// be nested inside an "extra_body" object rather than sitting at the top level.
func isAgnesImagesModel(modelName string) bool {
	modelName = strings.ToLower(strings.TrimSpace(modelName))
	return strings.HasPrefix(modelName, "agnes-image-2")
}

// normalizeAgnesImagesPayload reshapes a standard OpenAI /v1/images/generations
// payload into Agnes's variant, in place: top-level "response_format" and
// "image" are moved into an "extra_body" object (created if missing or if the
// existing value is not an object), while any pre-existing extra_body keys are
// preserved and every other field is left untouched. It is idempotent — once
// the fields are already nested (top-level absent) it is a no-op.
func normalizeAgnesImagesPayload(payload map[string]any) {
	if payload == nil {
		return
	}
	var pending map[string]any
	for _, key := range []string{"response_format", "image"} {
		value, ok := payload[key]
		if !ok {
			continue
		}
		if pending == nil {
			pending = make(map[string]any, 2)
		}
		pending[key] = value
		delete(payload, key)
	}
	if pending == nil {
		return
	}
	extraBody, _ := payload["extra_body"].(map[string]any)
	if extraBody == nil {
		extraBody = make(map[string]any, len(pending))
	}
	for key, value := range pending {
		extraBody[key] = value
	}
	payload["extra_body"] = extraBody
}
func sanitizeNanoBananaRequest(req *http.Request) error {
	return outGemini.SanitizeNanoBananaRequest(req)
}
