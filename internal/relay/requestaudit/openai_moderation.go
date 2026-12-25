package requestaudit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// openai_moderation.go — OpenAI 审查方法（next-1130 第 3 笔）。
// 参照 sub2api backend/internal/service/content_moderation.go:58-81（常量口径：
// 3000ms 预算、12000 runes 输入上限）与 340-384（text+image 结构化输入），
// LiteLLM moderations.py:138-275（类别评分读法）。与 sub2api 的差异按用户改动①：
// 不用独立凭据——复用现有渠道与渠道 key（走同一个 ChannelResolver 闸门/RPM），
// 渠道+模型必选无默认；不做 worker 队列/封禁计数/重试（超时/429 记「此方法未审」继续）。

// OpenAIModerationTimeout 单次审查预算（sub2api defaultContentModerationTimeoutMS 同值）。
const OpenAIModerationTimeout = 3 * time.Second

// maxModerationInputRunes 文本输入上限（sub2api maxModerationInputRunes 同值）。
const maxModerationInputRunes = 12000

// maxModerationImageBytes 保留单张图片 data URL 的 20 MiB 送审上限。
const maxModerationImageBytes = 20 << 20

// moderationAPIRequest / Response 是 /v1/moderations 的最小形状。
// input 可以是 string 或 [{type:text|image_url,...}]（结构化，sub2api ModerationInput 同法）。
type moderationAPIRequest struct {
	Model string `json:"model"`
	Input any    `json:"input"`
}

type moderationInputPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL *struct {
		URL string `json:"url"`
	} `json:"image_url,omitempty"`
}

type moderationAPIResponse struct {
	Results []struct {
		Flagged        bool               `json:"flagged"`
		Categories     map[string]bool    `json:"categories"`
		CategoryScores map[string]float64 `json:"category_scores"`
	} `json:"results"`
}

// ModerationResult 是一次 OpenAI 审查上游返回的原始评定（阈值尚未套用）：
// 类别标记与分数原样搬运，命中判定在 Auditor 里按 CategoryThresholds 做。
type ModerationResult struct {
	Categories     map[string]bool
	CategoryScores map[string]float64
	Flagged        bool
}

// ModerationInput contains only content OpenAI can review, plus reasons for omissions.
type ModerationInput struct {
	Text      string
	Images    []string
	Uncovered []string
}

func (i ModerationInput) empty() bool {
	return strings.TrimSpace(i.Text) == "" && len(i.Images) == 0
}

const (
	uncoveredAudio = "audio is not supported"
	uncoveredVideo = "video is not supported"
	oversizeImage  = "image exceeds 20 MiB"
)

type moderationCollector struct {
	ModerationInput
	text strings.Builder
}

func (c *moderationCollector) omit(reason string) {
	if !slices.Contains(c.Uncovered, reason) {
		c.Uncovered = append(c.Uncovered, reason)
	}
}

// extractModerationInput never sends an unparsed body as plain text.
func extractModerationInput(input RequestInput) ModerationInput {
	var c moderationCollector
	if input.Uncovered != "" {
		c.omit(input.Uncovered)
		return c.ModerationInput
	}
	if input.MultipartBoundary != "" {
		if err := c.multipart(input.Body, input.MultipartBoundary, input.MultipartAudioFile); err != nil {
			return ModerationInput{Uncovered: []string{"invalid or incomplete multipart body"}}
		}
	} else if len(bytes.TrimSpace(input.Body)) > 0 {
		root, ok := decodeJSONObject(input.Body)
		if !ok {
			return ModerationInput{Uncovered: []string{"invalid or incomplete JSON body"}}
		}
		// 认得出的 chat 形状只审最新一轮用户输入（见 extract_user_input.go）：静态系统
		// 提示、工具声明与历史工具轮既会把 12000 runes 吃满，也会刷出假的「部件不支持」。
		if content, ok := latestUserContent(root); ok {
			c.content(content)
		} else {
			c.content(root)
		}
	}
	c.Text = c.text.String()
	for offset, n := 0, 0; offset < len(c.Text); n++ {
		if n == maxModerationInputRunes {
			c.Text = c.Text[:offset]
			c.omit("text exceeds 12000 characters")
			break
		}
		_, width := utf8.DecodeRuneInString(c.Text[offset:])
		offset += width
	}
	// 一次业务请求最多审 maxModerationImagesPerRequest 张图（见 openai_moderation_multi.go）：
	// 超出的图不送审，但必须记成未审原因，不能静默丢掉。
	if len(c.Images) > maxModerationImagesPerRequest {
		c.Images = c.Images[:maxModerationImagesPerRequest]
		c.omit(uncoveredImagesOverLimit)
	}
	return c.ModerationInput
}

func (c *moderationCollector) addText(value string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	if c.text.Len() > 0 {
		c.text.WriteByte('\n')
	}
	c.text.WriteString(value)
}

// content walks content-bearing fields, never unrelated routing/config metadata.
func (c *moderationCollector) content(value any) {
	switch v := value.(type) {
	case string:
		switch {
		case strings.HasPrefix(v, "data:audio/"):
			c.omit(uncoveredAudio)
		case strings.HasPrefix(v, "data:video/"):
			c.omit(uncoveredVideo)
		case strings.HasPrefix(v, "data:image/"):
			c.image(v)
		default:
			c.addText(v)
		}
	case []any:
		for _, item := range v {
			c.content(item)
		}
	case map[string]any:
		kind, _ := v["type"].(string)
		switch kind {
		case "image", "image_url", "input_image":
			c.image(v)
			return
		case "audio", "audio_url", "input_audio":
			c.omit(uncoveredAudio)
			return
		case "video", "video_url", "input_video":
			c.omit(uncoveredVideo)
			return
		case "file", "input_file", "document":
			c.omit("file is not supported")
			return
		case "function_call_output", "tool_result":
			c.content(v["output"])
		case "", "message", "text", "input_text", "output_text":
		default:
			c.omit("content part is not supported")
		}
		for _, key := range []string{"messages", "system", "instructions", "content", "prompt", "negative_prompt", "input", "text", "query", "documents", "contents", "parts", "systemInstruction", "system_instruction"} {
			c.content(v[key])
		}
		for _, key := range []string{"image", "images", "image_url", "image_urls", "mask", "init_image", "reference_image", "reference_images", "input_reference", "base64Array"} {
			if media, ok := v[key]; ok && media != nil {
				c.image(media)
			}
		}
		for _, key := range []string{"input_audio", "audio_url", "audio"} {
			if audio := v[key]; audio != nil {
				// An audio object with only voice/format is an output setting, not input media.
				if settings, ok := audio.(map[string]any); !ok || key != "audio" || settings["data"] != nil || settings["url"] != nil || settings["id"] != nil {
					c.omit(uncoveredAudio)
				}
			}
		}
		for _, key := range []string{"video", "video_url", "input_video"} {
			if v[key] != nil {
				c.omit(uncoveredVideo)
			}
		}
		for _, key := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
			if media, ok := v[key].(map[string]any); ok {
				kind, _ := media["mimeType"].(string)
				if kind == "" {
					kind, _ = media["mime_type"].(string)
				}
				switch {
				case strings.HasPrefix(kind, "audio/"):
					c.omit(uncoveredAudio)
				case strings.HasPrefix(kind, "video/"):
					c.omit(uncoveredVideo)
				case strings.HasPrefix(kind, "image/"):
					c.image(media)
				default:
					c.omit("file is not supported")
				}
			}
		}
	case json.Number, bool:
		c.omit("non-text input is not supported")
	}
}

func (c *moderationCollector) image(value any) {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			c.image(item)
		}
		return
	case map[string]any:
		for _, key := range []string{"image_url", "url", "source", "fileUri", "file_uri", "file_id"} {
			if v[key] != nil {
				c.image(v[key])
				return
			}
		}
		if data, ok := v["data"].(string); ok {
			c.inlineImage(data, "")
			return
		}
	case string:
		v = strings.TrimSpace(v)
		lower := strings.ToLower(v[:min(len(v), len("data:audio/"))])
		switch {
		case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
			c.omit("remote image URL is not fetched")
			return
		case strings.HasPrefix(lower, "data:audio/"):
			c.omit(uncoveredAudio)
			return
		case strings.HasPrefix(lower, "data:video/"):
			c.omit(uncoveredVideo)
			return
		case strings.HasPrefix(lower, "data:image/"):
			header, data, ok := strings.Cut(v, ",")
			if ok && strings.HasSuffix(header, ";base64") {
				c.inlineImage(data, v)
				return
			}
		case len(v) >= 256:
			c.inlineImage(v, "")
			return
		}
	}
	c.omit("image reference or encoding is not supported")
}

func (c *moderationCollector) inlineImage(data, dataURL string) {
	if len(dataURL) > maxModerationImageBytes || len(data) > maxModerationImageBytes {
		c.omit(oversizeImage)
		return
	}
	encoding := base64.StdEncoding
	if !strings.HasSuffix(data, "=") {
		encoding = base64.RawStdEncoding
	}
	decoded, err := encoding.DecodeString(data)
	if err != nil || len(decoded) == 0 {
		c.omit("invalid inline image encoding")
		return
	}
	if dataURL != "" {
		c.Images = append(c.Images, dataURL)
		return
	}
	c.imageBytes(decoded)
}

func (c *moderationCollector) imageBytes(data []byte) {
	if len(data) > maxModerationImageBytes {
		c.omit(oversizeImage)
		return
	}
	kind := http.DetectContentType(data)
	if !strings.HasPrefix(kind, "image/") {
		c.omit("image format is not supported")
		return
	}
	prefix := "data:" + kind + ";base64,"
	if len(prefix)+base64.StdEncoding.EncodedLen(len(data)) > maxModerationImageBytes {
		c.omit(oversizeImage)
		return
	}
	c.Images = append(c.Images, prefix+base64.StdEncoding.EncodeToString(data))
}

func (c *moderationCollector) multipart(body []byte, boundary string, audioFile bool) error {
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		data, err := io.ReadAll(part)
		if err != nil {
			return err
		}
		if err := part.Close(); err != nil {
			return err
		}
		name := strings.TrimSuffix(part.FormName(), "[]")
		kind, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		sniffed := http.DetectContentType(data)
		switch {
		case audioFile && name == "file", strings.HasPrefix(kind, "audio/"), strings.HasPrefix(sniffed, "audio/"), name == "audio", name == "input_audio", name == "audio_file":
			c.omit(uncoveredAudio)
		case strings.HasPrefix(kind, "video/"), strings.HasPrefix(sniffed, "video/"):
			c.omit(uncoveredVideo)
		case strings.HasPrefix(kind, "image/"), strings.HasPrefix(sniffed, "image/"):
			c.imageBytes(data)
		case part.FileName() != "":
			c.omit("multipart file type is not supported")
		case name == "image", name == "images", name == "mask", name == "input_reference":
			c.image(string(data))
		case name == "", name == "model", name == "stream", name == "response_format", name == "size", name == "n", name == "quality", name == "style":
			// Routing and output controls are not content.
		case utf8.Valid(data) && (kind == "" || strings.HasPrefix(kind, "text/")):
			c.addText(string(data))
		default:
			c.omit("multipart content type is not supported")
		}
	}
}

// buildModerationAPIInput 组 /v1/moderations 的 input：无图纯文本直接送 string；
// 有图按结构化 parts（sub2api ModerationInput() 同法）。
func buildModerationAPIInput(text string, images []string) any {
	if len(images) == 0 {
		return text
	}
	parts := make([]moderationInputPart, 0, len(images)+1)
	if strings.TrimSpace(text) != "" {
		parts = append(parts, moderationInputPart{Type: "text", Text: text})
	}
	for _, image := range images {
		part := moderationInputPart{Type: "image_url"}
		part.ImageURL = &struct {
			URL string `json:"url"`
		}{URL: image}
		parts = append(parts, part)
	}
	return parts
}

// evaluateModeration 按类别阈值评定：显式写了阈值的类别用 score >= threshold；
// 没写的类别用 API 的类别标记（categories.xxx）。总体 flagged 只供排查、不作判据。
// 显式阈值类别但上游没给分数：不算命中也不算通过（「任何未覆盖不得记为该类别
// 通过」——它不进命中列表，但调用方不得以"未命中"反推该类安全；此处从简：不拦）。
func evaluateModeration(categories map[string]bool, scores map[string]float64, thresholds map[string]float64) []string {
	hitSeen := map[string]bool{}
	hits := make([]string, 0, 2)
	add := func(category string) {
		if !hitSeen[category] {
			hitSeen[category] = true
			hits = append(hits, category)
		}
	}
	for category, score := range scores {
		if threshold, ok := thresholds[category]; ok {
			if score >= threshold {
				add(category)
			}
			continue
		}
		if categories[category] {
			add(category)
		}
	}
	for category, flagged := range categories {
		if !flagged {
			continue
		}
		if _, scored := scores[category]; scored {
			continue // 已在上面按分数/标记判过
		}
		if _, hasThreshold := thresholds[category]; hasThreshold {
			continue // 显式阈值类别但无分数：不拦（见函数注释）
		}
		add(category)
	}
	return hits
}

// OpenAIModerationCaller reports called only when dispatched, including HTTP errors and timeouts.
type OpenAIModerationCaller func(ctx context.Context, channelID int, model string, input ModerationInput) (result *ModerationResult, called bool, err error)

// MarshalModerationBody preserves the live audit input shape in connectivity probes.
func MarshalModerationBody(upstreamModel string, input ModerationInput) ([]byte, error) {
	return json.Marshal(moderationAPIRequest{Model: upstreamModel, Input: buildModerationAPIInput(input.Text, input.Images)})
}

// NewChannelModerationCaller dispatches once with a three-second budget.
func NewChannelModerationCaller(resolve ChannelResolver) OpenAIModerationCaller {
	return func(ctx context.Context, channelID int, model string, input ModerationInput) (*ModerationResult, bool, error) {
		called := false
		if input.empty() {
			// 无输入：没有调用数（拍板口径），也不算错误——上层按「该方法无内容可审」处理。
			return nil, false, nil
		}
		payload, err := MarshalModerationBody(model, input)
		if err != nil {
			return nil, false, err
		}
		var result *ModerationResult
		call := func(baseURL, key string, client *http.Client, admit AdmitAuditCall) (int, error) {
			reqCtx, cancel := context.WithTimeout(ctx, OpenAIModerationTimeout)
			defer cancel()
			targetURL, err := joinModerationsURL(baseURL)
			if err != nil {
				return 0, err
			}
			req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(payload))
			if err != nil {
				return 0, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("User-Agent", dbmodel.DefaultGenericUA)
			client = oneShotClient(client)
			release, err := admit(reqCtx)
			if err != nil {
				return 0, err
			}
			defer release()
			resp, err := client.Do(req)
			called = true // 请求已发出（含超时/连接错）：计调用 1
			if err != nil {
				return 0, err
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil {
				return resp.StatusCode, err
			}
			if resp.StatusCode != http.StatusOK {
				if detail := moderationErrorDetail(data); detail != "" {
					return resp.StatusCode, fmt.Errorf("moderations upstream status %d (%s)", resp.StatusCode, detail)
				}
				return resp.StatusCode, fmt.Errorf("moderations upstream status %d", resp.StatusCode)
			}
			var parsed moderationAPIResponse
			if err := json.Unmarshal(data, &parsed); err != nil {
				return resp.StatusCode, fmt.Errorf("moderations response parse: %w", err)
			}
			if len(parsed.Results) == 0 {
				return resp.StatusCode, errors.New("moderations response has no results")
			}
			first := parsed.Results[0]
			result = &ModerationResult{Categories: first.Categories, CategoryScores: first.CategoryScores, Flagged: first.Flagged}
			return resp.StatusCode, nil
		}
		estTokens := estInputTokens(len(payload))
		if err := resolve(ctx, channelID, estTokens, call); err != nil {
			return nil, called, err
		}
		if result == nil {
			// resolver 没报错但也没产出：视为不可解析，按未审处理（不假装通过）。
			return nil, called, errors.New("moderations call produced no result")
		}
		return result, called, nil
	}
}

// joinModerationsURL 把 moderations 端点接到渠道 base_url 上。拼装规则与 decisions
// 完全一致（见 auditEndpointURL）：根 / /v1 / 尾斜杠 / 完整端点都不重复追加，
// 前缀与 query 保留；错误不回显 base_url。
func joinModerationsURL(baseURL string) (string, error) {
	return auditEndpointURL(baseURL, "/v1/moderations")
}
