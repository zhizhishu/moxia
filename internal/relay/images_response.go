package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// proxyNonStream 将上游非流式响应原样透传到下游，同时尽量提取 usage（避免解析巨大 b64_json）。
func proxyNonStream(c *gin.Context, respUp *http.Response) (*imagesUsage, bool, error) {
	usage, written, _, err := proxyNonStreamWithResponseID(c, respUp)
	return usage, written, err
}

func proxyNonStreamWithResponseID(c *gin.Context, respUp *http.Response) (*imagesUsage, bool, string, error) {
	if identity, enabled := passthroughIdentityFor(c); enabled && identityJSONContentType(respUp.Header.Get("Content-Type")) {
		cached, err := prepareIdentityBody(respUp.Body, identity)
		if err != nil {
			return nil, false, "", err
		}
		defer cached.Close()
		reader, err := cached.NewReader()
		if err != nil {
			return nil, false, "", err
		}
		defer reader.Close()
		copyResponse := *respUp
		copyResponse.Body = reader
		respUp = &copyResponse
	}
	ct := respUp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	c.Header("Content-Type", safeDownstreamContentType(ct))
	c.Status(respUp.StatusCode)

	scanner := newUsageScannerT2()
	idScanner := newResponsesIDScanner()

	buf := make([]byte, 32*1024)
	for {
		n, rerr := respUp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			scanner.Feed(chunk)
			idScanner.Feed(chunk)
			if _, werr := c.Writer.Write(chunk); werr != nil {
				return scanner.Usage(), true, idScanner.ID(), werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return scanner.Usage(), c.Writer.Written(), idScanner.ID(), rerr
		}
	}

	// 图片交付计数器已攒齐真正写到下游的 JSON，趁 count() 释放前只读这份副本。
	if delivery, ok := c.Writer.(*imagesDeliveryRecorder); ok && identityJSONContentType(ct) {
		captureImagesResponse(c, delivery.json.buf, scanner.Usage())
	}
	return scanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
}

// proxySSE 将上游 SSE 逐行解析 event/data/空行并透传到下游；首事件计为 FirstTokenTime；支持 FirstTokenTimeOut 切换。
type firstTokenMetrics interface {
	SetFirstTokenTime(time.Time)
}

// downstreamCommitReporter 由「需要知道真内容有没有落到下游」的 metrics 实现。
//
// 用途：proxySSE 的返回值 written 就是 c.Writer.Written()（raw protocol 等家族靠它
// + FirstToken 自己算提交口径），而图片链需要的是「真内容已提交」——注入的 keepalive
// 注释 (":\n\n") 会把 Written() 拉成 true 而什么都没提交。靠一个可选接口把「第一行真
// 上游内容写下去」这个事实报给调用方，不改 proxySSEWithOptions 的共享签名（raw protocol /
// videos 等家族零影响）。
type downstreamCommitReporter interface {
	recordDownstreamCommit()
}

// recordDownstreamCommitIfSupported 把「真内容已写给下游」报给实现了该接口的 metrics。
// 心跳注释不走这里（它们不算内容，主链同一口径：opener/心跳不提交）。
func recordDownstreamCommitIfSupported(metrics firstTokenMetrics) {
	if reporter, ok := metrics.(downstreamCommitReporter); ok && reporter != nil {
		reporter.recordDownstreamCommit()
	}
}

// rawStreamDeliveryTracker separates "the downstream stream is committed and
// must not be retried" from "real model content was delivered and may be
// billed". A synthesized/sanitized upstream error frame commits the stream but
// is not model content, so an error-only first frame never bills its usage.
type rawStreamDeliveryTracker struct {
	metrics     *rawProtocolRelayMetrics
	committed   bool
	realContent bool
}

func (t *rawStreamDeliveryTracker) SetFirstTokenTime(at time.Time) {
	if t == nil {
		return
	}
	t.committed = true
	t.realContent = true
	if t.metrics != nil {
		t.metrics.SetFirstTokenTime(at)
	}
}
func (t *rawStreamDeliveryTracker) recordDownstreamCommit() {
	if t == nil {
		return
	}
	t.committed = true
}

// imagesStreamCommit 是图片流式尝试的两件事的合并接收方：
//   - SetFirstTokenTime：首字时间（日志 Ftut / 运行时健康），转给 imagesRelayMetrics；
//   - recordDownstreamCommit：真内容已经写给下游（本次尝试的 DownstreamCommitted）。
type imagesStreamCommit struct {
	metrics   *imagesRelayMetrics
	committed bool
}

func (s *imagesStreamCommit) SetFirstTokenTime(t time.Time) {
	if s == nil || s.metrics == nil {
		return
	}
	s.metrics.SetFirstTokenTime(t)
}

func (s *imagesStreamCommit) recordDownstreamCommit() {
	if s == nil {
		return
	}
	s.committed = true
}

func proxySSE(ctx context.Context, c *gin.Context, respUp *http.Response, firstTokenTimeOutSec int, metrics firstTokenMetrics, scanAllData bool, clientSafeSecrets ...string) (*imagesUsage, bool, error) {
	var requestModel, actualModel string
	auditSecrets := clientSafeSecrets
	if commit, ok := metrics.(*imagesStreamCommit); ok && commit != nil && commit.metrics != nil {
		requestModel, actualModel = commit.metrics.RequestModel, commit.metrics.ActualModel
		if len(commit.metrics.failureSecrets) != 0 {
			auditSecrets = commit.metrics.failureSecrets
		}
	}
	usage, written, _, err := proxySSEWithOptions(ctx, c, respUp, firstTokenTimeOutSec, metrics, proxySSEOptions{
		ScanAllData:               scanAllData,
		RequestModel:              requestModel,
		Terms:                     []string{actualModel},
		HoldEventShell:            true,
		RedactUpstreamErrorEvents: true,
		ClientSafeSecrets:         clientSafeSecrets,
		AuditSecrets:              auditSecrets,
	})
	return usage, written, err
}

func internalResponseFromImagesGeneration(body io.Reader, requestModel, actualModel, outputFormat string) (*transformerModel.InternalLLMResponse, error) {
	var imageResp imagesGenerationAPIResponse
	if err := json.NewDecoder(body).Decode(&imageResp); err != nil {
		return nil, fmt.Errorf("failed to decode image generation response: %w", err)
	}
	return internalResponseFromImagesGenerationAPI(&imageResp, requestModel, actualModel, outputFormat)
}

func internalResponseFromImagesGenerationAPI(imageResp *imagesGenerationAPIResponse, requestModel, actualModel, outputFormat string) (*transformerModel.InternalLLMResponse, error) {
	if imageResp == nil {
		return nil, errors.New("image generation response is nil")
	}
	parts := make([]transformerModel.MessageContentPart, 0, len(imageResp.Data)+1)
	for _, item := range imageResp.Data {
		url := strings.TrimSpace(item.URL)
		if b64 := strings.TrimSpace(item.B64JSON); b64 != "" {
			mime := item.MimeType
			if mime == "" {
				mime = imageMediaType(outputFormat)
			}
			url = "data:" + mime + ";base64," + b64
		}
		if url == "" {
			continue
		}
		parts = append(parts, transformerModel.MessageContentPart{
			Type: "image_url",
			ImageURL: &transformerModel.ImageURL{
				URL: url,
			},
		})
	}
	if len(parts) == 0 {
		return nil, errors.New("image generation response did not contain image data")
	}

	finishReason := "stop"
	modelName := strings.TrimSpace(actualModel)
	if modelName == "" {
		modelName = requestModel
	}
	created := imageResp.Created
	if created == 0 {
		created = time.Now().Unix()
	}
	return &transformerModel.InternalLLMResponse{
		ID:      "img_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		Object:  "chat.completion",
		Created: created,
		Model:   modelName,
		Choices: []transformerModel.Choice{
			{
				Index: 0,
				Message: &transformerModel.Message{
					Role: "assistant",
					Content: transformerModel.MessageContent{
						MultipleContent: parts,
					},
				},
				FinishReason: &finishReason,
			},
		},
		Usage: internalUsageFromImagesUsage(imageResp.Usage),
	}, nil
}

func imageMediaType(outputFormat string) string {
	switch strings.ToLower(strings.TrimSpace(outputFormat)) {
	case "gif":
		return "image/gif"
	case "svg", "svg+xml":
		return "image/svg+xml"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "webp":
		return "image/webp"
	default:
		return "image/png"
	}
}

func internalUsageFromImagesUsage(u *imagesUsage) *transformerModel.Usage {
	if u == nil {
		return nil
	}
	promptTokens := int64(u.InputTokenCount())
	completionTokens := int64(u.OutputTokenCount())
	totalTokens := int64(u.TotalTokens)
	if totalTokens == 0 {
		totalTokens = promptTokens + completionTokens
	}
	usage := &transformerModel.Usage{
		PromptTokens:             promptTokens,
		CompletionTokens:         completionTokens,
		TotalTokens:              totalTokens,
		CacheCreationInputTokens: int64(u.CacheWriteTokenCount()),
		SeparateCacheInputTokens: u.HasSeparateCacheInputTokens(),
	}
	if cached := int64(u.CacheReadTokenCount()); cached > 0 {
		usage.PromptTokensDetails = &transformerModel.PromptTokensDetails{CachedTokens: cached}
	}
	if u.OutputTokensDetails != nil && u.OutputTokensDetails.ReasoningTokens > 0 {
		usage.CompletionTokensDetails = &transformerModel.CompletionTokensDetails{
			ReasoningTokens: int64(u.OutputTokensDetails.ReasoningTokens),
		}
	}
	add := func(dst *[]transformerModel.ModalityTokenCount, kind string, n int) {
		if n > 0 {
			*dst = append(*dst, transformerModel.ModalityTokenCount{Modality: kind, TokenCount: int64(n)})
		}
	}
	add(&usage.PromptModalityTokenDetails, "TEXT", u.InputTextTokens)
	add(&usage.PromptModalityTokenDetails, "IMAGE", u.InputImageTokens)
	add(&usage.PromptModalityTokenDetails, "CACHED_IMAGE", u.CachedImageTokens)
	add(&usage.CompletionModalityTokenDetails, "TEXT", u.OutputTextTokens)
	add(&usage.CompletionModalityTokenDetails, "IMAGE", u.OutputImageTokens)
	if u.ThinkingTokens > 0 {
		if usage.CompletionTokensDetails == nil {
			usage.CompletionTokensDetails = &transformerModel.CompletionTokensDetails{}
		}
		usage.CompletionTokensDetails.ReasoningTokens = int64(u.ThinkingTokens)
		usage.CompletionTokensDetails.ReasoningTokensPresent = true
	}
	return usage
}
