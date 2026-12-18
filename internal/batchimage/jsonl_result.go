package batchimage

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/zhizhishu/moxia/internal/batchimage/staticsvg"
)

// ResultImage 是从结果里解析出来的一张图。
type ResultImage struct {
	Role     string
	MimeType string
	Data     []byte
}

// ParsedResult 是一条子请求的结果。
type ParsedResult struct {
	Usage *batchUsage
	// Key 是结果行回带的 key。**可能为空**——部分上游不回填，此时由调用方按行序兜底。
	Key    string
	Images []ResultImage
	// Text 是随图一起回来的文本（模型有时会多说一句），仅用于排查。
	Text string
	// Error 非空表示这一条在上游侧失败了。
	Error *ResultError
}

// ResultError 是上游对单条子请求给出的错误。
type ResultError struct {
	Code    string
	Message string
}

// resultEnvelope 是结果对象里的一行。
//
// 上游可能给三种包法，都要认：
//  1. {"key":..,"response":{...}}            —— Gemini File API 批处理
//  2. {"key":..,"response":{...},"error":{}} —— 同上的失败行
//  3. {"instance":{...},"prediction":{...}}  —— Vertex 批处理
//
// 认不出来就当失败行处理并带上原因，**绝不跳过**：跳过会让这个 custom_id
// 永远停在 pending，客户端一直等。
type resultEnvelope struct {
	Key      string           `json:"key"`
	Response *geminiResponse  `json:"response"`
	Error    *resultErrorBody `json:"error"`
	// Vertex 形状
	Prediction *geminiResponse `json:"prediction"`
	Instance   json.RawMessage `json:"instance"`
}

type resultErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

// geminiResponse 是 GenerateContentResponse 里我们关心的部分。
type geminiResponse struct {
	Usage      *batchUsage `json:"usageMetadata"`
	Candidates []struct {
		Content struct {
			Parts []struct {
				Thought       bool   `json:"thought"`
				Role          string `json:"role"`
				ImageMetadata struct {
					Role          string `json:"role"`
					ReferenceType string `json:"referenceType"`
				} `json:"imageMetadata"`
				Text       string `json:"text"`
				InlineData *struct {
					MimeType string `json:"mimeType"`
					Data     string `json:"data"`
				} `json:"inlineData"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	// PromptFeedback 是整条请求被拒时的形状（安全策略等）。
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
}

// ParseResults 逐行解析结果对象。
//
// 【流式解析，不整个读进内存】一批 200 条、每条几张图，整份读进来可能是几百 MB。
// 用 bufio.Scanner 逐行处理，内存占用只跟单行大小有关。
//
// onLine 回调拿到的 lineNumber 是**结果对象里的行号（1-based）**，调用方拿它做索引，
// 也拿它做"对不上时到底哪一行坏了"的排查线索。
// onLine 返回 errStopResultScan 可让解析**立刻停止且不算失败**。
// 这是给"找到目标就收工"的单图取图路径用的：结果流可能几百 MB，
// 目标行已经在手上还继续读，等于把整批下载一遍只为丢弃。
func ParseResults(reader io.Reader, onLine func(lineNumber int, result ParsedResult) error) error {
	if reader == nil {
		return fmt.Errorf("batch image: nil result reader")
	}
	scanner := bufio.NewScanner(reader)
	// 单行可能很大（一张 base64 图就可能几 MB）。默认 64KB 的 token 上限会直接
	// 报 "token too long"，而那个错误信息完全看不出是图太大。
	scanner.Buffer(make([]byte, 0, 256*1024), maxResultLineBytes)

	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		if err := onLine(lineNumber, parseResultLine(raw)); err != nil {
			if errors.Is(err, errStopResultScan) {
				return nil
			}
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("batch image: read result line %d: %w", lineNumber+1, err)
	}
	return nil
}

// errStopResultScan 是 onLine 用来"提前收工"的哨兵。故意不导出：
// 它表达的是"我已拿到想要的东西"，不是业务错误，不该出现在对外错误里。
var errStopResultScan = errors.New("batch image: stop result scan")

// maxResultLineBytes 是单行结果的上限。
//
// Bounded base64 framing for long 8K/layered outputs.
const maxResultLineBytes = 130 << 20

// parseResultLine 解析一行，任何解析失败都变成一条带错误的 ParsedResult。
func parseResultLine(raw []byte) ParsedResult {
	var envelope resultEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return ParsedResult{Error: &ResultError{
			Code:    "invalid_result_line",
			Message: "upstream result line is not valid JSON",
		}}
	}

	parsed := ParsedResult{Key: strings.TrimSpace(envelope.Key)}

	if envelope.Error != nil {
		code := strings.TrimSpace(envelope.Error.Status)
		if code == "" {
			code = fmt.Sprintf("upstream_%d", envelope.Error.Code)
		}
		message := strings.TrimSpace(envelope.Error.Message)
		if message == "" {
			message = "upstream reported an error for this item"
		}
		parsed.Error = &ResultError{Code: code, Message: message}
		return parsed
	}

	// Vertex 形状：prediction 里放 response，instance 里带 key。
	response := envelope.Response
	if response == nil && envelope.Prediction != nil {
		response = envelope.Prediction
		if parsed.Key == "" && len(envelope.Instance) > 0 {
			var instance struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(envelope.Instance, &instance); err == nil {
				parsed.Key = strings.TrimSpace(instance.Key)
			}
		}
	}

	if response == nil {
		parsed.Error = &ResultError{
			Code:    "missing_response",
			Message: "upstream result line has neither response nor prediction",
		}
		return parsed
	}

	if response.PromptFeedback != nil && strings.TrimSpace(response.PromptFeedback.BlockReason) != "" {
		parsed.Error = &ResultError{
			Code:    "blocked",
			Message: "request was blocked: " + strings.TrimSpace(response.PromptFeedback.BlockReason),
		}
		return parsed
	}

	invalidData := false
	parsed.Usage = response.Usage
	for _, candidate := range response.Candidates {
		for _, part := range candidate.Content.Parts {
			if part.Thought {
				continue
			}
			if part.InlineData != nil && part.InlineData.Data != "" {
				if len(part.InlineData.Data) > base64.StdEncoding.EncodedLen(48<<20) {
					continue
				}
				data, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
				if err != nil || len(data) == 0 {
					invalidData = true
					continue
				}
				mime := normalizeImageMime(part.InlineData.MimeType)
				switch mime {
				case "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp", "image/heic":
				case "image/svg+xml":
					if !staticsvg.Valid(data) {
						continue
					}
				default:
					continue
				}
				role := strings.ToLower(part.ImageMetadata.Role)
				if role == "" {
					role = strings.ToLower(part.ImageMetadata.ReferenceType)
				}
				if role == "" {
					role = strings.ToLower(part.Role)
				}
				parsed.Images = append(parsed.Images, ResultImage{Role: role,
					MimeType: mime,
					Data:     data,
				})
				continue
			}
			if text := strings.TrimSpace(part.Text); text != "" {
				if parsed.Text == "" {
					parsed.Text = text
				} else {
					parsed.Text += "\n" + text
				}
			}
		}
	}

	if len(parsed.Images) == 0 && invalidData {
		parsed.Error = &ResultError{Code: "invalid_image_data", Message: "upstream returned invalid base64 image data"}
		return parsed
	}
	if len(parsed.Images) == 0 {
		// 有响应但没有图：多半是被安全策略挡了或模型只回了文字。
		// 必须变成错误，否则这一条会显示"成功但零张图"。
		message := "upstream returned no image"
		if parsed.Text != "" {
			message += ": " + truncateText(parsed.Text, 200)
		}
		parsed.Error = &ResultError{Code: "no_image_returned", Message: message}
	}
	return parsed
}

// normalizeImageMime 兜底推断图片类型。
//
// 上游偶尔不回 mimeType；这时按 PNG 处理并把类型串补全，因为后面取图/打包
// 都要靠它决定 Content-Type 和扩展名，空着会让客户端拿不到可用的文件。
func normalizeImageMime(mime string) string {
	mime = strings.ToLower(strings.TrimSpace(mime))
	if mime == "" {
		return "image/png"
	}
	return mime
}

// ImageExtension 把 mime 映射成扩展名（用于文件名与 ZIP 条目）。
func ImageExtension(mime string) string {
	switch normalizeImageMime(mime) {
	case "image/png":
		return "png"
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	case "image/svg+xml":
		return "svg"
	case "image/heic":
		return "heic"
	default:
		// 未知类型用 png 作为扩展名比留空好：留空会让下载下来的文件打不开，
		// 而 Content-Type 仍然如实反映真实类型。
		return "png"
	}
}
