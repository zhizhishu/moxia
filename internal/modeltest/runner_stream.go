package modeltest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tmaxmax/go-sse"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
)

// isBenignUpstreamStreamEnd 判断上游 SSE 流读取错误是否属于「自然断流」：上游没发
// data:[DONE] / 完整事件边界就关闭连接（go-sse 报 io.ErrUnexpectedEOF，错误串为
// "go-sse: unexpected end of input"）。这类算正常结束而非协议错误，应按流结束收尾，
// 而不是当硬错误上报、触发换渠道。与 relay.isBenignUpstreamStreamEnd 语义一致（该函数
// 未导出，模型测试包不宜 import relay，故本地复制一份）。
func isBenignUpstreamStreamEnd(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	normalized := strings.ToLower(err.Error())
	return strings.Contains(normalized, "unexpected end of input") || strings.Contains(normalized, "eof")
}

// firstStreamToolCallID 取一条流式分片里的首个非空 tool call id。
//
// Anthropic 的 tool_use 在 content_block_start 里给出完整 id，后续
// input_json_delta 分片也带同一个 id——首个非空胜出即可。
func firstStreamToolCallID(msg *transformermodel.Message) string {
	if msg == nil {
		return ""
	}
	for _, toolCall := range msg.ToolCalls {
		if id := strings.TrimSpace(toolCall.ID); id != "" {
			return id
		}
	}
	return ""
}

// modelTestStreamEnvelope 是流式回复里「合成消息不带、但来源判断要看」的两个编号原文。
// 只在内存里交给探针（behavior/provenance.go 判前缀形态），不落库、不下发。
type modelTestStreamEnvelope struct {
	ResponseID      string
	FirstToolCallID string
	// DeclaredModel 是流里第一个非空的上游自报模型名（先看审计专用字段，Gemini 只写那里）。
	DeclaredModel string
}

func transformModelTestStream(ctx context.Context, adapter transformermodel.Outbound, response *http.Response) (*transformermodel.InternalLLMResponse, error) {
	return transformModelTestStreamWithEnvelope(ctx, adapter, response, nil)
}

// transformModelTestStreamWithEnvelope 同 transformModelTestStream，另把流里的上游编号写进 envelope
// （可为 nil）。合成消息与原版逐字节一致：编号走旁路，不改变渠道测试和探针看到的观测结果。
func transformModelTestStreamWithEnvelope(ctx context.Context, adapter transformermodel.Outbound, response *http.Response, envelope *modelTestStreamEnvelope) (*transformermodel.InternalLLMResponse, error) {
	if response == nil || response.Body == nil {
		return nil, fmt.Errorf("response is nil")
	}

	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "text/event-stream") {
		return adapter.TransformResponse(ctx, response)
	}

	var text strings.Builder
	var reasoning strings.Builder
	var usage *transformermodel.Usage
	// 签名与结束原因按「最后见到」收集：流式适配器把每个 thinking 块的签名作为
	// 一整段放在 Delta.ReasoningSignature（Anthropic signature_delta / redacted
	// 标记 / 其它 provider 密文标签都走这条通道），把真实 stop 原因放在终块
	// FinishReason。合成消息必须携带真实值——否则截断会被硬标成 stop 触发早停
	// 豁免误判，有签名的上游会被本地丢字段成「无签名」。
	signatureSeen := 0
	lastSignature := ""
	finishReason := ""
	// 顶层 id 与首个 tool call id 单独收：合成消息原本不带它们（探针不看），
	// 但来源判断要判它们的**前缀形态**（req_vrtx_ / msg_bdrk_ / tool_<n> /
	// tooluse_ / toolu_bdrk_，见 behavior/provenance.go）。流式分支是探针的
	// 常走路径（Anthropic 渠道强制 Stream=true），不在这里带出去，
	// 信封里就永远只有自报模型名。
	streamID := ""
	firstToolCallID := ""
	streamModel := ""
	readCfg := &sse.ReadConfig{MaxEventSize: 1024 * 1024}
	for ev, err := range sse.Read(response.Body, readCfg) {
		if err != nil {
			// Upstream may close the connection without a data:[DONE] / terminal event
			// (go-sse surfaces this as io.ErrUnexpectedEOF, "go-sse: unexpected end of
			// input"). Treat that natural stream end as a normal finish so the probe
			// verdict below falls through to the content/reasoning check instead of
			// being reported as a hard error and flipping the channel. Mirrors
			// relay.isBenignUpstreamStreamEnd (unexported there, so copied locally).
			if isBenignUpstreamStreamEnd(err) {
				break
			}
			return nil, err
		}
		streamResp, err := adapter.TransformStream(ctx, []byte(ev.Data))
		if err != nil {
			return nil, err
		}
		if streamResp == nil {
			continue
		}
		if streamResp.Usage != nil {
			usage = streamResp.Usage
		}
		if streamID == "" && strings.TrimSpace(streamResp.ID) != "" {
			streamID = strings.TrimSpace(streamResp.ID)
		}
		if streamModel == "" {
			streamModel = strings.TrimSpace(streamResp.UpstreamDeclaredModel)
			if streamModel == "" {
				streamModel = strings.TrimSpace(streamResp.Model)
			}
		}
		for _, choice := range streamResp.Choices {
			if choice.Message != nil {
				if content := messageText(choice.Message); content != "" {
					text.WriteString(content)
				}
				if rc := choice.Message.GetReasoningContent(); rc != "" {
					reasoning.WriteString(rc)
				}
				if choice.Message.ReasoningSignature != nil && *choice.Message.ReasoningSignature != "" {
					signatureSeen++
					lastSignature = *choice.Message.ReasoningSignature
				}
				if firstToolCallID == "" {
					firstToolCallID = firstStreamToolCallID(choice.Message)
				}
			}
			if choice.Delta != nil {
				if content := messageText(choice.Delta); content != "" {
					text.WriteString(content)
				}
				if rc := choice.Delta.GetReasoningContent(); rc != "" {
					reasoning.WriteString(rc)
				}
				if choice.Delta.ReasoningSignature != nil && *choice.Delta.ReasoningSignature != "" {
					signatureSeen++
					lastSignature = *choice.Delta.ReasoningSignature
				}
				if firstToolCallID == "" {
					firstToolCallID = firstStreamToolCallID(choice.Delta)
				}
			}
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				finishReason = *choice.FinishReason
			}
		}
		if modelTestStreamTerminalEvent(ev.Type, ev.Data, streamResp) {
			break
		}
	}

	content := strings.TrimSpace(text.String())
	// Thinking/reasoning models emit reasoning tokens first and may exhaust the
	// max_tokens probe before reaching the final content. Accept the response as
	// valid if either content or reasoning is non-empty.
	if content == "" && strings.TrimSpace(reasoning.String()) == "" {
		// The stream ran to its terminal event (a mid-stream disconnect surfaces as a
		// read error above), so the upstream completed normally and simply produced no
		// text. Report exactly that and don't guess at a cause: the usual reason is the
		// model stopping on max_tokens before its first content token.
		return nil, fmt.Errorf("upstream completed the stream without producing any content or reasoning text")
	}
	message := &transformermodel.Message{
		Role: "assistant",
		Content: transformermodel.MessageContent{
			Content: &content,
		},
	}
	// Carry the accumulated reasoning onto the synthesized message so a reasoning-only
	// stream (a thinking model that emitted reasoning but no final content within the
	// probe window) is accepted by the caller's parsedHasReasoningContent check instead
	// of being judged an empty response.
	if reasoningContent := strings.TrimSpace(reasoning.String()); reasoningContent != "" {
		message.SetReasoningContent(reasoningContent)
	}
	// 单一签名 = 单个 thinking 块，与拼接后的 reasoning 文本无损对应，可以带。
	// 多个签名意味着多个 thinking 块，拼接文本无法与任一签名无损关联——不带，
	// 让探针按「无签名」如实处理，而不是挑一个冒充（不盲拼）。
	if signatureSeen == 1 {
		message.ReasoningSignature = &lastSignature
	}
	// 顶层 id 与首个 tool call id 走旁路交给调用方（envelope），**不写进合成消息**：
	// 合成消息是渠道「测试」按钮和全部探针共用的观测结果，往里塞一个只有 id 的
	// ToolCalls 元素会改变别的消费者看到的东西。来源判断只要编号形态，旁路足够。
	if envelope != nil {
		envelope.ResponseID = streamID
		envelope.FirstToolCallID = firstToolCallID
		envelope.DeclaredModel = streamModel
	}
	// 真实结束原因；流没给出（如中途断开）就留空，不猜 stop——空值在
	// glitch 探针里不会触发早停豁免，是保守且诚实的「未知」。
	var finishReasonPtr *string
	if finishReason != "" {
		finishReasonPtr = &finishReason
	}
	return &transformermodel.InternalLLMResponse{
		Choices: []transformermodel.Choice{{
			Index:        0,
			Message:      message,
			FinishReason: finishReasonPtr,
		}},
		Usage: usage,
	}, nil
}

func modelTestStreamTerminalEvent(eventType string, data string, resp *transformermodel.InternalLLMResponse) bool {
	if resp != nil && resp.Object == "[DONE]" {
		return true
	}
	if strings.HasPrefix(strings.TrimSpace(data), "[DONE]") {
		return true
	}
	switch strings.TrimSpace(eventType) {
	case "message_stop", "response.completed":
		return true
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &envelope); err != nil {
		return false
	}
	switch strings.TrimSpace(envelope.Type) {
	case "message_stop", "response.completed":
		return true
	default:
		return false
	}
}
