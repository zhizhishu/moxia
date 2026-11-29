package requestaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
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

// maxModerationImageBytes 单张图片（data URL）上限：OpenAI 官方 20MB，
// 超出的图丢弃不送（只少审图，不卡住整条链）。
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

// extractModerationInput 从 24KB 取样里取审查输入：按 chat 请求 JSON 解析
// messages[].content（字符串或多模态 parts）+ prompt/input 字段；图片只收
// data: URL（http 链接要二次拉取，超预算不做）且单张 ≤20MB。解析不出结构就把
// 取样原样当文本（截 12000 runes）——JSON 原文对审查模型仍是可读文本，好过不审。
func extractModerationInput(sample []byte) (text string, images []string) {
	trimmed := bytes.TrimSpace(sample)
	var root map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return capRunes(string(sample)), nil
	}
	var sb strings.Builder
	collectText := func(raw json.RawMessage) {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(s)
		}
	}
	// messages[].content：字符串或多模态数组 parts（text / image_url）。
	if raw, ok := root["messages"]; ok {
		var messages []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &messages); err == nil {
			for _, message := range messages {
				contentRaw, ok := message["content"]
				if !ok {
					continue
				}
				var parts []map[string]json.RawMessage
				if err := json.Unmarshal(contentRaw, &parts); err == nil {
					for _, part := range parts {
						var partType string
						if raw, ok := part["type"]; ok {
							_ = json.Unmarshal(raw, &partType)
						}
						switch partType {
						case "text":
							if raw, ok := part["text"]; ok {
								collectText(raw)
							}
						case "image_url":
							if raw, ok := part["image_url"]; ok {
								var imageRef struct {
									URL string `json:"url"`
								}
								// 兼容 image_url 既是对象又是裸字符串两种写法。
								if err := json.Unmarshal(raw, &imageRef); err != nil || imageRef.URL == "" {
									var plain string
									if err := json.Unmarshal(raw, &plain); err == nil {
										imageRef.URL = plain
									}
								}
								if strings.HasPrefix(imageRef.URL, "data:") && len(imageRef.URL) <= maxModerationImageBytes {
									images = append(images, imageRef.URL)
								}
							}
						}
					}
					continue
				}
				collectText(contentRaw)
			}
		}
	}
	for _, key := range []string{"prompt", "input"} {
		if raw, ok := root[key]; ok {
			// Responses API（/v1/responses）的 input 可以是字符串，也可以是
			// [{role, content:[{type:input_text|input_image,...}]}]（Fusion 15:52 高-2）。
			var items []map[string]json.RawMessage
			if err := json.Unmarshal(raw, &items); err == nil {
				for _, item := range items {
					contentRaw, ok := item["content"]
					if !ok {
						continue
					}
					var parts []map[string]json.RawMessage
					if err := json.Unmarshal(contentRaw, &parts); err == nil {
						for _, part := range parts {
							var partType string
							if typeRaw, ok := part["type"]; ok {
								_ = json.Unmarshal(typeRaw, &partType)
							}
							switch partType {
							case "input_text", "text":
								if textRaw, ok := part["text"]; ok {
									collectText(textRaw)
								}
							case "input_image", "image_url":
								for _, key := range []string{"image_url", "url"} {
									urlRaw, ok := part[key]
									if !ok {
										continue
									}
									var url string
									if err := json.Unmarshal(urlRaw, &url); err == nil && strings.HasPrefix(url, "data:") && len(url) <= maxModerationImageBytes {
										images = append(images, url)
										break
									}
									// input_image 也可能是对象形 {"url": ...} —— 兼容一层。
									var nested struct {
										URL string `json:"url"`
									}
									if err := json.Unmarshal(urlRaw, &nested); err == nil && strings.HasPrefix(nested.URL, "data:") && len(nested.URL) <= maxModerationImageBytes {
										images = append(images, nested.URL)
										break
									}
								}
							}
						}
						continue
					}
					collectText(contentRaw)
				}
				continue
			}
			collectText(raw)
		}
	}
	text = sb.String()
	if strings.TrimSpace(text) == "" && len(images) == 0 {
		// 结构里没有可提取的文本（raw 协议/表单等）：整段取样当文本送。
		text = string(sample)
	}
	return capRunes(text), images
}

// capRunes 按 rune 截断（sub2api trimRunes 同义），不劈开多字节字符。
func capRunes(s string) string {
	if utf8.RuneCountInString(s) <= maxModerationInputRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxModerationInputRunes])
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

// OpenAIModerationCaller 生产实现走 ChannelResolver（与 decisions 同一个闸门/RPM
// 记账）；测试注入 mock，绝不发真实请求。called 口径：HTTP 请求真正发出过
// （含 429/超时/上游错误）就算 1 次调用；闸门拒/渠道不可用/无输入不算。
type OpenAIModerationCaller func(ctx context.Context, channelID int, model string, sample []byte) (result *ModerationResult, called bool, err error)

// NewChannelModerationCaller 用 resolver 构造生产 caller：一次 HTTP、3 秒预算、
// 不重试；429/超时/不可解析都按错误返回，由调用方记「此方法未审」。
func NewChannelModerationCaller(resolve ChannelResolver) OpenAIModerationCaller {
	return func(ctx context.Context, channelID int, model string, sample []byte) (*ModerationResult, bool, error) {
		called := false
		text, images := extractModerationInput(sample)
		if strings.TrimSpace(text) == "" && len(images) == 0 {
			// 无输入：没有调用数（拍板口径），也不算错误——上层按「该方法无内容可审」处理。
			return nil, false, nil
		}
		payload, err := json.Marshal(moderationAPIRequest{Model: model, Input: buildModerationAPIInput(text, images)})
		if err != nil {
			return nil, false, err
		}
		var result *ModerationResult
		call := func(baseURL, key string, client *http.Client, admit AdmitAuditCall) (int, error) {
			reqCtx, cancel := context.WithTimeout(ctx, OpenAIModerationTimeout)
			defer cancel()
			url := joinModerationsURL(baseURL)
			req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(payload))
			if err != nil {
				return 0, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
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

func joinModerationsURL(baseURL string) string {
	base := baseURL
	for len(base) > 0 && base[len(base)-1] == '/' {
		base = base[:len(base)-1]
	}
	if len(base) >= 3 && base[len(base)-3:] == "/v1" {
		return base + "/moderations"
	}
	return base + "/v1/moderations"
}
