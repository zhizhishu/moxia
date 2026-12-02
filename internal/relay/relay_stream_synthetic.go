package relay

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

func (ra *relayAttempt) handleNonStreamResponseAsStream(ctx context.Context, response *http.Response, outAdapter model.Outbound) error {
	// 单响应路径：这条"流"只有一个分片，标记从头开始，永远判不出换模型。
	// 必须清：同一个 attempt 可能先跑过一条真流（goto 重试）才走到这里，同时清掉
	// 那次流的首字时间（否则 3774 的 IsZero 守卫会拒绝给本份回复盖章）。
	ra.resetResponseObservationForNewResponse()

	limitUpstreamResponseBody(response)
	// Decompress any upstream Content-Encoding before the outbound parses the body. The
	// claude/anthropic outbound advertises gzip,deflate,br,zstd and the shared transport has
	// DisableCompression=true, so Go does not auto-decompress here. The three sibling response
	// paths (handleStreamResponse, handleStreamResponseAsNonStream, handleResponse) all unwrap;
	// this fallback path is reached when an anthropic stream is retried as non-stream after
	// 502/503/504/520, and without this line a compressed 200 JSON fails to parse, silently
	// breaking the whole stream-to-non-stream fallback feature.
	if err := unwrapResponseEncoding(response); err != nil {
		return fmt.Errorf("failed to unwrap upstream response encoding: %w", err)
	}
	internalResponse, err := outAdapter.TransformResponse(ctx, response)
	if err != nil {
		log.Warnf("failed to transform fallback non-stream response: %v", err)
		return fmt.Errorf("failed to transform fallback non-stream response: %w", err)
	}
	ra.captureUpstreamDeclaredModel(internalResponse)
	// Same response, capture envelope ids before the client projection.
	ra.captureUpstreamEnvelope(internalResponse)
	ra.captureUpstreamIdentity(internalResponse)
	// Project only the copy handed to the inbound adapter. The original keeps C
	// and system_fingerprint for the attempt-scoped observation above.
	internalResponse = ra.projectClientResponse(internalResponse)

	ra.c.Header("Content-Type", "text/event-stream")
	ra.c.Header("Cache-Control", "no-cache")
	ra.c.Header("Connection", "keep-alive")
	ra.c.Header("X-Accel-Buffering", "no")
	ra.c.Header("X-Octopus-Stream-Fallback", "non-stream-upstream")

	if err := ra.requestState.commitBusiness(); err != nil {
		return err
	}
	ra.wroteMeaningfulDownstream = true
	ra.releaseRescueDeadline()
	for _, chunk := range internalResponseToStreamChunks(internalResponse) {
		data, err := ra.inAdapter.TransformStream(ctx, chunk)
		if err != nil {
			log.Warnf("failed to transform fallback stream: %v", err)
			return fmt.Errorf("failed to transform fallback stream: %w", err)
		}
		if len(data) == 0 {
			continue
		}
		// 凭据脱敏: 转换出的调用端 SSE chunk 在写下游前逐事件还原。此路径在写首字前
		// 已 commit (wroteMeaningfulDownstream=true), 还原失败只能带内报错, 不能 failover。
		if restored, rerr := ra.restoreClientStreamSse(data); rerr != nil {
			log.Errorf("redact: fallback stream restore failed: %v", rerr)
			return fmt.Errorf("redact: fallback stream restore failed: %w", rerr)
		} else {
			data = restored
		}
		if len(data) == 0 {
			continue
		}
		if ra.metrics != nil && ra.metrics.FirstTokenTime.IsZero() {
			ra.setFirstTokenTime(time.Now())
		}
		if _, err := ra.c.Writer.Write(data); err != nil {
			log.Infof("client disconnected during fallback stream write: %v", err)
			return fmt.Errorf("client disconnected during fallback stream write: %w", err)
		}
		ra.c.Writer.Flush()
	}
	// 凭据脱敏: 逐 chunk 还原时若最后一个事件以半截占位符收尾, 还原器会把该通道整段
	// (含被并进去的真实前缀文字) 缓冲, 仅 finish() 才吐。主链路 handleStreamResponse
	// 在终止写出前会 flushRedactRestore; 这条非流转流兜底路径原本漏了收尾 flush, 半截
	// 尾部连同真实内容被静默丢弃。缓冲里的终止事件排在未吐内容之后 (队列按序), 故此处
	// 唯一一次 flush 吐出的尾帧仍严格在终止标记之前。失败按失败回传, 不追加成功结束。
	if tail, ferr := ra.redactFlushClientSse(); ferr != nil {
		log.Errorf("redact: fallback stream tail flush failed: %v", ferr)
		return fmt.Errorf("redact: fallback stream tail flush failed: %w", ferr)
	} else if len(tail) > 0 {
		if _, werr := ra.c.Writer.Write(tail); werr != nil {
			log.Infof("client disconnected during fallback stream tail write: %v", werr)
			return fmt.Errorf("client disconnected during fallback stream tail write: %w", werr)
		}
		ra.c.Writer.Flush()
	}
	log.Infof("stream fallback emitted non-stream upstream response")
	return nil
}

func internalResponseToStreamChunks(resp *model.InternalLLMResponse) []*model.InternalLLMResponse {
	if resp == nil {
		return nil
	}

	chunks := make([]*model.InternalLLMResponse, 0, len(resp.Choices)+2)
	base := func() *model.InternalLLMResponse {
		return &model.InternalLLMResponse{
			ID:                resp.ID,
			Object:            "chat.completion.chunk",
			Created:           resp.Created,
			Model:             resp.Model,
			SystemFingerprint: resp.SystemFingerprint,
			ServiceTier:       resp.ServiceTier,
		}
	}

	start := base()
	if resp.Usage != nil {
		start.Usage = resp.Usage
	}
	chunks = append(chunks, start)

	for _, choice := range resp.Choices {
		if choice.Message != nil {
			for _, delta := range messageToSyntheticDeltas(choice.Index, choice.Message) {
				chunk := base()
				chunk.Choices = []model.Choice{delta}
				chunks = append(chunks, chunk)
			}
		}
		finishReason := choice.FinishReason
		if finishReason == nil {
			stop := "stop"
			finishReason = &stop
		}
		finish := base()
		finish.Choices = []model.Choice{{
			Index:        choice.Index,
			Delta:        &model.Message{Role: "assistant"},
			FinishReason: finishReason,
		}}
		chunks = append(chunks, finish)
	}

	if resp.Usage != nil {
		usage := base()
		usage.Usage = resp.Usage
		chunks = append(chunks, usage)
	}
	return chunks
}

func messageToSyntheticDeltas(index int, msg *model.Message) []model.Choice {
	if msg == nil {
		return nil
	}
	deltas := make([]model.Choice, 0, 4)
	// Carry reasoning content together with its Anthropic thinking signature in the
	// same delta. The Anthropic inbound stream synthesizer only emits a
	// signature_delta while the thinking content block is still open (it does not
	// open one itself), so the signature must accompany the reasoning chunk;
	// otherwise the rebuilt thinking block loses its signature and the next turn is
	// rejected by Anthropic. A signature with no reasoning text is still forwarded
	// so it is not silently dropped.
	reasoning := strings.TrimSpace(deref(msg.ReasoningContent))
	signature := strings.TrimSpace(deref(msg.ReasoningSignature))
	if reasoning != "" || signature != "" {
		reasoningDelta := &model.Message{Role: "assistant"}
		if reasoning != "" {
			text := *msg.ReasoningContent
			reasoningDelta.ReasoningContent = &text
		}
		if signature != "" {
			sig := *msg.ReasoningSignature
			reasoningDelta.ReasoningSignature = &sig
		}
		deltas = append(deltas, model.Choice{
			Index: index,
			Delta: reasoningDelta,
		})
	}
	if text := messageText(msg); text != "" {
		deltas = append(deltas, model.Choice{
			Index: index,
			Delta: &model.Message{
				Role: "assistant",
				Content: model.MessageContent{
					Content: &text,
				},
			},
		})
	}
	// Preserve image parts (msg.Images plus any image parts inlined in
	// MultipleContent). Without this, an Anthropic stream that falls back to a
	// non-stream upstream loses generated images when re-synthesized as a stream.
	// The downstream OpenAI inbound merges Delta.Images / Delta.Content.MultipleContent
	// back into the aggregated message.
	if images := messageImageParts(msg); len(images) > 0 {
		deltas = append(deltas, model.Choice{
			Index: index,
			Delta: &model.Message{
				Role:   "assistant",
				Images: images,
			},
		})
	}
	if len(msg.ToolCalls) > 0 {
		copied := append([]model.ToolCall(nil), msg.ToolCalls...)
		deltas = append(deltas, model.Choice{
			Index: index,
			Delta: &model.Message{
				Role:      "assistant",
				ToolCalls: copied,
			},
		})
	}
	if len(deltas) == 0 {
		deltas = append(deltas, model.Choice{
			Index: index,
			Delta: &model.Message{Role: "assistant"},
		})
	}
	return deltas
}

func messageText(msg *model.Message) string {
	if msg == nil {
		return ""
	}
	if msg.Content.Content != nil {
		return *msg.Content.Content
	}
	var builder strings.Builder
	for _, part := range msg.Content.MultipleContent {
		if strings.EqualFold(strings.TrimSpace(part.Type), "text") && part.Text != nil {
			builder.WriteString(*part.Text)
		}
	}
	return builder.String()
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// messageImageParts collects image content parts carried by a message so the
// non-stream -> stream synthesizer does not drop generated images. It includes
// both msg.Images (where providers like Gemini-via-OpenAI place generated
// images) and any image parts inlined in Content.MultipleContent.
func messageImageParts(msg *model.Message) []model.MessageContentPart {
	if msg == nil {
		return nil
	}
	parts := make([]model.MessageContentPart, 0, len(msg.Images)+len(msg.Content.MultipleContent))
	parts = append(parts, msg.Images...)
	for _, part := range msg.Content.MultipleContent {
		if isImagePart(part) {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return parts
}

func isImagePart(part model.MessageContentPart) bool {
	if part.ImageURL != nil {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(part.Type)) {
	case "image", "image_url":
		return true
	default:
		return false
	}
}
