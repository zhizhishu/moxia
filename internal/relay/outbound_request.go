package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/zhizhishu/moxia/internal/client"
	"github.com/zhizhishu/moxia/internal/helper"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	authropicOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/authropic"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// channelOutboundBaseURL 决定这次尝试打向哪个 base URL。规则与重构前
// relayAttempt.outboundBaseURL 完全一致：
//   - 自定义渠道（type 6）的地址是最终请求地址：不拼聊天路径，也不拼嵌入路径；
//     绝对地址覆盖（ParseEndpointOverride）仍然生效，嵌入判断留在分支内，
//     「勾了 embeddings 且配了绝对嵌入地址」不会被聊天地址盖掉。
//   - 嵌入判断必须在其它渠道类型判断之前：否则勾了 embeddings、又配了
//     openai_embeddings_path 的渠道会把嵌入请求打到聊天地址上。
func channelOutboundBaseURL(channel *dbmodel.Channel, req *model.InternalLLMRequest) string {
	if channel == nil {
		return ""
	}
	if channel.Type == outbound.OutboundTypeCustomOpenAIChat {
		embedding := req != nil && req.IsEmbeddingRequest()
		return channel.VerbatimRequestBaseURL(embedding)
	}
	if req != nil && req.IsEmbeddingRequest() {
		return channel.GetOpenAIEmbeddingsBaseUrl()
	}
	return channel.GetBaseUrl()
}

// transformOutboundAttempt 以已选 adapter 和 Key 做单次 TransformRequest。
// VerbatimUpstreamURL 只在这一次变换内置位（自定义渠道的嵌入适配器看到它就不再
// 拼接 /v1/embeddings），返回前恢复原值，下一跳渠道不会继承。
func transformOutboundAttempt(
	ctx context.Context,
	adapter model.Outbound,
	channel *dbmodel.Channel,
	key string,
	req *model.InternalLLMRequest,
) (*http.Request, error) {
	previousVerbatim := req.TransformOptions.VerbatimUpstreamURL
	if channel != nil {
		req.TransformOptions.VerbatimUpstreamURL = channel.Type == outbound.OutboundTypeCustomOpenAIChat
	}
	outboundRequest, err := adapter.TransformRequest(ctx, req, channelOutboundBaseURL(channel, req), key)
	req.TransformOptions.VerbatimUpstreamURL = previousVerbatim
	return outboundRequest, err
}

// outboundWireFields belong to one serialization pass. Keep the shaped values,
// including pointer identity (e.g. Codex's non-nil empty instructions sentinel).
// VerbatimUpstreamURL is scoped more narrowly by transformOutboundAttempt.
type outboundWireFields struct {
	stream                *bool
	previousResponseID    *string
	messages              []model.Message
	responsesInputRaw     json.RawMessage
	responsesInstructions *string
	stop                  *model.Stop
}

func captureOutboundWireFields(req *model.InternalLLMRequest) outboundWireFields {
	return outboundWireFields{
		stream:                req.Stream,
		previousResponseID:    req.PreviousResponseID,
		messages:              slices.Clone(req.Messages),
		responsesInputRaw:     slices.Clone(req.ResponsesInputRaw),
		responsesInstructions: req.ResponsesInstructions,
		stop:                  req.Stop,
	}
}

func (f outboundWireFields) restore(req *model.InternalLLMRequest) {
	req.Stream = f.stream
	req.PreviousResponseID = f.previousResponseID
	req.Messages = f.messages
	req.ResponsesInputRaw = f.responsesInputRaw
	req.ResponsesInstructions = f.responsesInstructions
	req.Stop = f.stop
}

// outboundRetryOptions are decisions owned by ordinary forwarding. Racers pass nil:
// they do not run same-key recovery, the rejected-digest filter or the Images bridge.
type outboundRetryOptions struct {
	dropResponsesSessionCursor    bool
	dropResponsesEncryptedContent bool
	forceNonStreamUpstream        bool
}

type preparedOutboundAttempt struct {
	request                      *http.Request
	originalStream               *bool
	forwardedPreviousResponseID  *string
	forceResponsesStreamUpstream bool
	forceAnthropicStreamUpstream bool
	bridgeImages                 bool
}

// outboundStreamDecision 记录这次出站「实际发给上游的 stream 形态」由谁决定（不是下游
// 客户端的原始意图）。生产普通/竞速与检测准备共用这一个判定点，两边打到上游的流式形态
// 因此同源。
type outboundStreamDecision struct {
	forceResponsesStream bool
	forceAnthropicStream bool
	stream               bool
}

// decideOutboundUpstreamStream 按本次 adapter 与渠道身份决定上游 stream，并把决定就地
// 写回内部请求（transform 序列化读的就是它）。forceNonStreamUpstream 来自调用方：普通
// 转发传自己的重试决定，检测准备传 shouldPreferAnthropicNonStreamUpstream 的口径。
func (ra *relayAttempt) decideOutboundUpstreamStream(adapter model.Outbound, forceNonStreamUpstream bool) outboundStreamDecision {
	if forceNonStreamUpstream {
		stream := false
		ra.internalRequest.Stream = &stream
		return outboundStreamDecision{stream: false}
	}
	if ra.rawResponsesPassthroughActive() {
		stream := ra.internalRequest.Stream != nil && *ra.internalRequest.Stream
		return outboundStreamDecision{stream: stream}
	}
	decision := outboundStreamDecision{
		forceResponsesStream: ra.shouldForceOpenAIResponsesStreamUpstream(adapter) && !forceNonStreamUpstream,
		forceAnthropicStream: ra.shouldForceAnthropicStreamUpstream() && !forceNonStreamUpstream,
	}
	switch {
	case decision.forceResponsesStream || decision.forceAnthropicStream:
		stream := true
		ra.internalRequest.Stream = &stream
	case forceNonStreamUpstream:
		stream := false
		ra.internalRequest.Stream = &stream
	}
	decision.stream = ra.internalRequest.Stream != nil && *ra.internalRequest.Stream
	return decision
}

// prepareOutboundAttempt runs after the caller's mapping and channel shaping. That
// stage owns the initial protocol history bridges and is not repeated on same-key
// retries. Here only the serialization pass is rolled back; attemptBase still owns
// restoration between keys/channels, and the racer owns its isolated request.
func (ra *relayAttempt) prepareOutboundAttempt(
	ctx context.Context,
	adapter model.Outbound,
	retry *outboundRetryOptions,
	recordPath func(string),
) (preparedOutboundAttempt, error) {
	req := ra.internalRequest
	original := captureOutboundWireFields(req)
	prepared := preparedOutboundAttempt{originalStream: original.stream}

	var forceNonStreamUpstream bool
	if retry != nil {
		forceNonStreamUpstream = retry.forceNonStreamUpstream
	} else {
		forceNonStreamUpstream = ra.shouldPreferAnthropicNonStreamUpstream()
	}
	// A raw body carries the client's original stream flag. Once a retry changes
	// the upstream stream shape (stream->non-stream), the raw body must not
	// overwrite the freshly transformed body: exit raw passthrough and bind the
	// wire body/response parser to the same mode.
	rawPassthrough := ra.rawResponsesPassthroughActive() && !forceNonStreamUpstream
	nativeMessages := ra.planNativeMessages(adapter)
	if forceNonStreamUpstream {
		nativeMessages = nativeMessagesPlan{}
	}
	if nativeMessages.FallbackReason != "" {
		log.Infof("never messages passthrough falls back to conversion on channel %s: %s", ra.channel.Name, nativeMessages.FallbackReason)
		if nativeMessages.StripOwnership {
			stripNativeMessagesOwnership(req)
		}
	}
	if !rawPassthrough && ra.rawResponsesPassthroughEligible() {
		// The raw-passthrough contract still runs the session ownership rules; when
		// they would strip/rewrite anything this attempt takes the existing
		// conversion path so the protection is identical to before.
		if reason, stripEncrypted := ra.rawPassthroughOwnershipFallbackReason(); reason != "" {
			log.Infof("never responses passthrough falls back to conversion on channel %s: %s", ra.channel.Name, reason)
			if stripEncrypted {
				stripResponsesEncryptedContent(req)
			}
		}
	}
	if rawPassthrough {
		prepared.forwardedPreviousResponseID = req.PreviousResponseID
	} else {
		if retry != nil && retry.dropResponsesSessionCursor {
			if original.previousResponseID != nil && ra.shouldBridgePlainResponsesCodexHistory() {
				ra.applyPlainResponsesCodexHistoryForPreviousResponseID(*original.previousResponseID)
			}
			req.PreviousResponseID = nil
		} else {
			ra.prepareResponsesSessionCursor(adapter)
		}
		prepared.forwardedPreviousResponseID = req.PreviousResponseID

		if retry != nil && retry.dropResponsesEncryptedContent {
			stripResponsesEncryptedContent(req)
		} else {
			ra.prepareResponsesEncryptedContent(adapter)
			if retry != nil {
				// Rebuilding can bring back a remembered rejection; remove just those
				// ciphertexts so the rest of the continuation still reaches upstream.
				if rejected := knownRejectedResponsesEncryptedDigests(ra.encryptedRejectSessionKey()); len(rejected) > 0 {
					if stripResponsesEncryptedContentMatching(req, rejected) {
						log.Infof("stripped previously rejected encrypted reasoning content for this session on channel %s", ra.channel.Name)
					}
				}
			}
		}

		// Scan only after all history/cursor merges and encrypted-content handling,
		// so the merged text is covered. A failure aborts before any wire preparation;
		// redaction only publishes replacement fields on success. The caller retains
		// ownership of the shaped request on this early exit, just as for shaping errors.
		if err := ra.applyInboundRedaction(); err != nil {
			return prepared, err
		}
	}

	decision := ra.decideOutboundUpstreamStream(adapter, forceNonStreamUpstream)
	if ra.metrics != nil && ra.metrics.testReceipt != nil {
		ra.metrics.testReceipt.Stream = decision.stream
	}
	prepared.forceResponsesStreamUpstream = decision.forceResponsesStream
	prepared.forceAnthropicStreamUpstream = decision.forceAnthropicStream
	if retry != nil && ra.shouldBridgeImageGenerationToImages() {
		// The bridge owns its payload, including the prepared history; it uses the
		// original downstream stream preference, not the adapter's upstream one.
		req.Stream = original.stream
		prepared.bridgeImages = true
		return prepared, nil
	}

	// Pair tools only on the wire. The stored chat transcript keeps pending calls.
	if ra.chatHistoryRebuilt {
		req.Messages = normalizeChatToolCallPairing(req.Messages)
	}
	// Third-party Chat omits the key on this wire. Keep the projection through
	// copyHeaders (Codex session headers also read it), but not into a retry.
	promptCacheKey := req.PromptCacheKey
	defer func() { req.PromptCacheKey = promptCacheKey }()
	outboundRequest, err := transformOutboundAttempt(ctx, adapter, ra.channel, ra.usedKey.ChannelKey, req)
	original.restore(req)
	if err != nil {
		if retry != nil {
			log.Warnf("failed to create request: %v", err.Error())
		}
		return prepared, fmt.Errorf("failed to create request: %w", err)
	}
	if rawPassthrough {
		raw := req.RawRequest
		outboundRequest.Body = io.NopCloser(bytes.NewReader(raw))
		outboundRequest.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(raw)), nil
		}
		outboundRequest.ContentLength = int64(len(raw))
		outboundRequest.TransferEncoding = nil
	} else if nativeMessages.Active && len(nativeMessages.Body) > 0 {
		raw := nativeMessages.Body
		outboundRequest.Body = io.NopCloser(bytes.NewReader(raw))
		outboundRequest.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(raw)), nil
		}
		outboundRequest.ContentLength = int64(len(raw))
		outboundRequest.TransferEncoding = nil
	}

	if recordPath != nil && outboundRequest != nil && outboundRequest.URL != nil {
		path := outboundRequest.URL.EscapedPath()
		if path == "" {
			path = outboundRequest.URL.Path
		}
		recordPath(path)
	}
	// 参数覆盖（嵌入请求在其中摘掉 stream，见 applyParamOverrideForRequest）。
	if err := applyParamOverrideForRequest(outboundRequest, ra.channel.ParamOverride, ra.internalRequest); err != nil {
		return prepared, err
	}
	if ra.channel.Type == outbound.OutboundTypeGemini && ra.channel.ParamOverride != nil && *ra.channel.ParamOverride != "" {
		if err := sanitizeNanoBananaRequest(outboundRequest); err != nil {
			return prepared, err
		}
	}
	// Only the post-override bytes are the actual wire body. If reading consumes
	// part of the body and fails, abort rather than sending a truncated request.
	ra.metrics.stageOutboundCacheSummary(nil)
	if upstreamRequestBodyLogEnabled() {
		snapshot, err := snapshotOutboundRequestBody(outboundRequest)
		if err != nil {
			return prepared, err
		}
		// Summarize the full post-override copy before body-log truncation.
		ra.metrics.stageOutboundCacheSummary(outboundCacheSummaryFor(snapshot, ra.channel))
		if len(snapshot) > 0 {
			ra.metrics.SetUpstreamRequestBody(snapshot)
		}
	}
	ra.copyHeaders(outboundRequest)
	if nativeMessages.Active {
		ra.restoreNativeMessagesHeaders(outboundRequest)
	}
	ra.alignShapedClaudeUserAgent(outboundRequest, nativeMessages.Active)
	if ra.channel != nil && ra.channel.Type == outbound.OutboundTypeAnthropic {
		if err := authropicOutbound.ValidateFinalMessagesWireRequest(outboundRequest); err != nil {
			return prepared, err
		}
	}
	prepared.request = outboundRequest
	return prepared, nil
}

func resetOutboundResponseState(outAdapter model.Outbound) {
	if r, ok := outAdapter.(interface{ ResetResponseState() }); ok {
		r.ResetResponseState()
	}
}

// prepareOutboundHTTPClient preserves the final wire header casing and applies
// the attempt's TLS face before selecting the direct or proxied client. The
// caller supplies an empty face for embeddings and other non-CLI traffic.
func prepareOutboundHTTPClient(req *http.Request, channel *dbmodel.Channel, tlsFace string) (*http.Request, *http.Client, error) {
	if !client.HasClientHeaderOrder(req.Context()) {
		lowercaseAnthropicCLIHeaderNames(req.Header)
	}
	if tlsFace != "" {
		req = req.WithContext(client.WithTLSFace(req.Context(), tlsFace))
	}
	httpClient, err := helper.ChannelHttpClientContext(req.Context(), channel)
	return req, httpClient, err
}
