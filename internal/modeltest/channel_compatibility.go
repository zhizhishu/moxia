package modeltest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// Narrow the request-local copy before endpoint conversion. Retries and races
// can then only see this key. Never fetch a key by global ID or mutate a draft.
func pinTestKey(ch *dbmodel.Channel, id int) (*dbmodel.Channel, bool) {
	var selected *dbmodel.Channel
	for _, key := range ch.Keys {
		if key.ID != id {
			continue
		}
		if selected != nil || !key.Enabled || strings.TrimSpace(key.ChannelKey) == "" || (key.ChannelID != 0 && key.ChannelID != ch.ID) {
			return nil, false
		}
		copy := *ch
		copy.Keys = []dbmodel.ChannelKey{key}
		selected = &copy
	}
	return selected, selected != nil
}

// Only channel compatibility checks opt into streaming. Model verification and
// creative generation have their own sample budgets and must not inherit these.
func (s *RelaySender) channelStream() bool {
	return s.checkStream != nil && *s.checkStream
}

func (s *RelaySender) anthropicBudget() int {
	if s.checkStream != nil {
		return 1024
	}
	return relayAnthropicMaxTokens
}

func (r *modelRunner) checkCompatibility(ctx context.Context, sender *RelaySender, prompt string) bool {
	stream := r.request.Stream == nil || *r.request.Stream
	sender.checkStream = &stream
	// A single diagnostic must not fan out into concurrent paid calls or race a
	// different key to a misleading green result. This is a sender-local copy.
	sender.channel.RaceMode = false
	// Card summary mode sends many requests. Other checks retain the full relay
	// log, not a second model_test summary with a made-up aggregate attempt.
	sender.SetSuppressRelayLog(r.request.ChannelID > 0 && !r.request.AuditLog)
	var receipt *relay.ChannelTestReceipt
	status, parsed, err := sender.sendWithRelayHandler(ctx, modelverify.Ask{Prompt: prompt}, func(c *gin.Context) *transformermodel.InternalLLMResponse {
		receipt = relay.ObserveChannelTest(c)
		relay.HandlerForChannelTest(sender.inboundType, c, sender.channel)
		return relay.InternalTestResponse(c)
	})
	row := &r.result
	row.ChannelID = sender.channel.ID
	row.ChannelName = channelDisplayName(&sender.channel)
	row.UpstreamModel = sender.requestModel
	if receipt != nil {
		row.RelayLogHandled = receipt.Settled
		row.IsStream = receipt.Stream
		row.Attempts = receipt.Attempts
		for i := len(row.Attempts) - 1; i >= 0; i-- {
			a := row.Attempts[i]
			if a.Status != dbmodel.AttemptSuccess && a.Status != dbmodel.AttemptFailed {
				continue
			}
			row.ChannelKeyID, row.UpstreamPath = a.ChannelKeyID, a.UpstreamPath
			if a.HTTPStatus > 0 {
				status = a.HTTPStatus
			}
			if a.ModelName != "" {
				row.UpstreamModel = a.ModelName
			}
			if a.OutputIncompleteReason != "" && err == nil {
				err = fmt.Errorf("incomplete response: %s", a.OutputIncompleteReason)
			}
			break
		}
	}
	// Once an SSE header is committed it remains HTTP 200 even on failure.
	// A non-nil partial message is never a substitute for the relay verdict.
	if receipt == nil || !receipt.Settled || !receipt.Success {
		if receipt != nil && receipt.Failure != "" && (err == nil || status == http.StatusOK) {
			err = errors.New(receipt.Failure)
		} else if err == nil {
			err = errors.New("channel test did not reach a successful relay terminal")
		}
	}
	var up *modelverify.UpstreamStatusError
	if errors.As(err, &up) && status != http.StatusOK {
		status = up.Status
	}
	row.StatusCode = status
	if err == nil {
		row.ResponseKind = channelReplyKind(parsed)
		if row.ResponseKind == "" {
			err = errors.New("channel returned no usable response")
		}
	}
	if err != nil {
		r.fail(err)
		row.ErrorCode = channelFailureCode(status, err)
		return false
	}
	row.ResponsePreview = responsePreview(parsed)
	if parsed.Usage != nil {
		row.InputTokens = parsed.Usage.PromptTokens
		row.OutputTokens = parsed.Usage.CompletionTokens
	}
	row.Success = true
	return true
}

func channelReplyKind(resp *transformermodel.InternalLLMResponse) string {
	if resp == nil {
		return ""
	}
	if responsePreview(resp) != "" {
		return "text"
	}
	for _, c := range resp.Choices {
		if firstStreamToolCallID(c.Message) != "" || firstStreamToolCallID(c.Delta) != "" {
			return "tool_call"
		}
	}
	if parsedHasReasoningContent(resp) {
		return "reasoning"
	}
	return ""
}

// Admin diagnostics only: do not feed text classifications into credential
// quarantine, routing, retries or the public error projection.
func channelFailureCode(status int, err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case IsChannelGateBusy(err):
		return "channel_rate_limited"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(msg, "context deadline exceeded"):
		return "timeout"
	case status == 403 && strings.Contains(msg, "workspace daily budget") && strings.Contains(msg, "exceeded"):
		return "workspace_budget_exceeded"
	case status == 403 && strings.Contains(msg, "rejected by proxy policy"):
		return "upstream_policy_denied"
	case status == 402 && strings.Contains(msg, "fewer max_tokens"):
		return "output_budget_too_large"
	case status == 402:
		return "payment_required"
	case (status == 401 || status == 403) && (strings.Contains(msg, "invalid_api_key") || strings.Contains(msg, "invalid api key")):
		return "invalid_credential"
	case status == 403:
		return "upstream_forbidden"
	case status == 401:
		return "upstream_unauthorized"
	case strings.Contains(msg, "stream ended"), strings.Contains(msg, "stream truncated"), strings.Contains(msg, "incomplete response"):
		return "response_incomplete"
	case status == http.StatusOK:
		return "invalid_response"
	default:
		return "channel_test_failed"
	}
}

// relayInboundFor 把测试端点名映射成 relay 入站协议与合成请求路径。
func relayInboundFor(endpointName string) (inbound.InboundType, error) {
	normalized, err := normalizeEndpoint(endpointName)
	if err != nil {
		return 0, err
	}
	switch normalized.name {
	case "openai_chat", customTestEndpointName:
		return inbound.InboundTypeOpenAIChat, nil
	case "openai_responses":
		return inbound.InboundTypeOpenAIResponse, nil
	case "anthropic_messages":
		return inbound.InboundTypeAnthropic, nil
	case "gemini_generate_content":
		return inbound.InboundTypeGemini, nil
	case embeddingTestEndpointName:
		return inbound.InboundTypeOpenAIEmbedding, nil
	default:
		// systemone / images 等端点在调用侧已被各自的分支接走，到这里说明
		// 出现了新的端点名：拒绝而不是悄悄按 chat 发。
		return 0, fmt.Errorf("测试端点 %s 不支持经 relay 链路发送", endpointName)
	}
}
