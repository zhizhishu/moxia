package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/client"
	"github.com/zhizhishu/moxia/internal/helper"
	resp "github.com/zhizhishu/moxia/internal/httperror"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

// rawProtocolAttempt 是不带渠道闸门票的入口（单测与「没有票」的调用）。
//
// 生产路径走 rawProtocolAttemptWithGate（raw_protocol.go 的选路循环把这次尝试的
// gateTicket 一并传下去，让封口落在实际发送层）；本函数保持原签名只为不改变旧调用面，
// 行为与“没有票”的闸门语义完全一致：不封口、不退还，全部交给调用方。
func rawProtocolAttempt(
	ctx context.Context,
	options RawProtocolOptions,
	c *gin.Context,
	bc *bodycache.BodyCache,
	isMultipart bool,
	boundary string,
	jsonPayload map[string]any,
	stream bool,
	channel *model.Channel,
	channelKey string,
	firstTokenTimeOutSec int,
	metrics *rawProtocolRelayMetrics,
	actualModel string,
	clientSessionKey string,
	forwardCompactCursor bool,
) (statusCode int, written bool, usage *imagesUsage, upstreamCT string, upstreamResponseID string, err error) {
	var decision *rawResponsesOwnershipDecision
	if isResponsesCompactRawProtocol(options) {
		reqTokenID, reqUserID := 0, 0
		if metrics != nil {
			reqTokenID, reqUserID = metrics.APIKeyID, metrics.UserID
		} else if c != nil {
			reqTokenID, reqUserID = c.GetInt("api_key_id"), c.GetInt("user_id")
		}
		d := rawCompactOwnershipDecision(ctx, options, jsonPayload, channelIDOf(channel), 0, "", false, reqTokenID, reqUserID, channel)
		d.ForwardCompactCursor = forwardCompactCursor
		decision = &d
	}
	return rawProtocolAttemptWithGate(ctx, options, c, bc, isMultipart, boundary, jsonPayload, stream, channel, channelKey, firstTokenTimeOutSec, metrics, actualModel, clientSessionKey, decision, 0, nil)
}

func channelIDOf(channel *model.Channel) int {
	if channel == nil {
		return 0
	}
	return channel.ID
}

// rawProtocolAttemptWithGate 转发一次 raw 协议请求。gateTicket 是选路循环为本次尝试
// 占到的渠道闸门票：票由调用方持有并在收尾 Release（并发位），本函数只在本地 URL/body/
// 头/HTTP client 全部构造成功、紧贴真实 Do 之前封口（Seal==字节出门，此后 RPM/TPM 不退）。
func rawProtocolAttemptWithGate(
	ctx context.Context,
	options RawProtocolOptions,
	c *gin.Context,
	bc *bodycache.BodyCache,
	isMultipart bool,
	boundary string,
	jsonPayload map[string]any,
	stream bool,
	channel *model.Channel,
	channelKey string,
	firstTokenTimeOutSec int,
	metrics *rawProtocolRelayMetrics,
	actualModel string,
	clientSessionKey string,
	rawDecision *rawResponsesOwnershipDecision,
	channelKeyID int,
	gateTicket *balancer.GateAdmission,
) (statusCode int, written bool, usage *imagesUsage, upstreamCT string, upstreamResponseID string, err error) {
	targetURL, err := rawProtocolTargetURL(channel, options)
	if err != nil {
		return 0, false, nil, "", "", fmt.Errorf("failed to build raw protocol url: %w", err)
	}
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		return 0, false, nil, "", "", fmt.Errorf("failed to parse raw protocol url: %w", err)
	}
	mergeRequestQuery(parsedURL, c.Request.URL.Query())

	var bodyReader io.Reader
	var contentType string
	var outBoundary string
	rawCompact := false
	compactForeignOwner := false
	forwardCompactCursor := false
	if isResponsesCompactRawProtocol(options) {
		decision := rawDecision
		if decision == nil {
			reqTokenID, reqUserID := 0, 0
			if metrics != nil {
				reqTokenID, reqUserID = metrics.APIKeyID, metrics.UserID
			} else if c != nil {
				reqTokenID, reqUserID = c.GetInt("api_key_id"), c.GetInt("user_id")
			}
			d := rawCompactOwnershipDecision(ctx, options, jsonPayload, channelIDOf(channel), channelKeyID, "", false, reqTokenID, reqUserID, channel)
			decision = &d
		}
		rawCompact = decision.RawCompactAllowed
		compactForeignOwner = decision.CompactStripEncrypted
		forwardCompactCursor = decision.ForwardCompactCursor
		if decision.CompactFallbackReason != "" {
			log.Infof("raw responses compact passthrough falls back to conversion on channel %s: %s", channel.Name, decision.CompactFallbackReason)
		}
	}

	if rawCompact {
		src, rerr := bc.NewReader()
		if rerr != nil {
			return 0, false, nil, "", "", fmt.Errorf("failed to read raw request body: %w", rerr)
		}
		raw, rerr := io.ReadAll(src)
		_ = src.Close()
		if rerr != nil {
			return 0, false, nil, "", "", fmt.Errorf("failed to read raw request body: %w", rerr)
		}
		bodyReader = bytes.NewReader(raw)
	} else if isMultipart {
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		contentType = mw.FormDataContentType()
		outBoundary = mw.Boundary()
		bodyReader = pr

		safe.SafeGo("raw-multipart-writer", func() {
			src, err := bc.NewReader()
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			defer src.Close()

			if err := copyMultipartReplaceModel(src, boundary, mw, actualModel); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if err := mw.Close(); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_ = pw.Close()
		})
	} else {
		if jsonPayload == nil {
			return 0, false, nil, "", "", errors.New("nil json payload")
		}
		attemptPayload := make(map[string]any, len(jsonPayload)+1)
		deepCopy := isResponsesCompactRawProtocol(options) || compactForeignOwner
		for k, v := range jsonPayload {
			if deepCopy {
				attemptPayload[k] = cloneRawJSONValue(v)
			} else {
				attemptPayload[k] = v
			}
		}
		if _, hadModel := jsonPayload["model"]; hadModel || !options.OmitAbsentModel {
			attemptPayload["model"] = actualModel
		}
		if isResponsesCompactRawProtocol(options) && !forwardCompactCursor {
			delete(attemptPayload, "previous_response_id")
		}
		if compactForeignOwner {
			removeEncryptedContentFields(attemptPayload)
		}
		if isResponsesCompactRawProtocol(options) {
			sanitizeRawResponsesPayloadInputItemIDs(attemptPayload)
		}
		b, err := json.Marshal(attemptPayload)
		if err != nil {
			return 0, false, nil, "", "", fmt.Errorf("failed to marshal json: %w", err)
		}
		bodyReader = bytes.NewReader(b)
		contentType = "application/json"
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, parsedURL.String(), bodyReader)
	if err != nil {
		return 0, false, nil, "", "", fmt.Errorf("failed to create request: %w", err)
	}
	// 真实出站请求体快照（开关关闭时不读 body，零影响）。JSON 按发出去的字节原样记；
	// multipart（音频转写等）只记摘要，二进制不落库。
	//
	// 先拍进本次尝试私有的临时 sink，只有真正越过 beginStandaloneSend 发送门禁后才
	// 提交到共享 metrics。这样后续尝试在本地门禁（如救援方案撤销）被拒时，不会覆盖
	// 先前已发出尝试已经捕获的归档请求体/暂存附件快照。
	bodyLog := metrics.bodyLog()
	attemptBodyLog := newRawAttemptBodyLog(bodyLog)
	if isMultipart {
		captureOutboundMultipartBody(attemptBodyLog, bc, boundary, outBoundary, actualModel)
	} else if err := captureOutboundJSONBody(req, attemptBodyLog); err != nil {
		discardRawAttemptBodyLog(attemptBodyLog)
		return 0, false, nil, "", "", err
	}
	if rawCompact {
		applyRawResponsesPassthroughHeaders(req, c, channelKey)
	} else {
		copyHeadersToUpstream(req, c, channel, channelKey, contentType, stream)
	}

	// 🔴 身份头与握手面容必须**同生同死**，所以只留这一个接缝。
	//
	// 原来这是两段独立的判断：`isResponsesCompactRawProtocol(options)` 决定发不发
	// codex 身份头，而 `channelTLSFace(channel)` 对**所有** raw endpoint 都套 codex
	// 面容。于是 /completions、/audio/transcriptions、/rerank 这些非 compact 端点
	// 在 Responses 类型渠道上，线上是：
	//     ClientHello = 真 codex rustls（ALPN h2+http/1.1）
	//     User-Agent  = 通用 Chrome 桌面 UA（copyHeadersToUpstream 只补通用 UA）
	//     Originator  = 没有
	// 也就是「握手声称 codex_cli_rs、头声称浏览器、还缺真 CLI 必带的身份对」——
	// 一个自相矛盾的强指纹组合，比两边都不装更像机器。
	//
	// 修法取"绑在一起"而不是"收窄 face 条件"：只要戴了 CLI 面容，就必须同时具备
	// 与之配套的身份头；不戴面容就走通用头。两种形态各自自洽，绝不会再出现
	// 握手与头互相打脸。isResponsesCompactRawProtocol 之外的端点因此不再被单方面
	// 套上 codex 面容 —— 它们本来也拿不到 codex 身份（这些端点不是 codex 协议）。
	isCodexLeg := isResponsesCompactRawProtocol(options) && shouldApplyChannelCloak(channel.Cloak)
	face := channelTLSFace(channel)
	if isCodexLeg {
		// Echo the downstream client's own codex UA on this leg too (its Originator is then
		// derived from that UA's leading token, keeping the pair inseparable): the raw path
		// has no relayAttempt, so read it straight off the gin request context
		// (User-Agent is hop-by-hop-filtered in copyHeadersToUpstream, so it is only here).
		inboundUserAgent := ""
		inboundOriginator := ""
		if c != nil && c.Request != nil {
			inboundUserAgent = c.Request.UserAgent()
			inboundOriginator = c.Request.Header.Get("Originator")
		}
		applyCodexHeaderDefaultsForChannel(req, rawProtocolCodexIdentity(jsonPayload, clientSessionKey, actualModel), resolveFingerprintForChannel(channel), channel, inboundUserAgent, inboundOriginator)
	} else {
		// 不戴 CLI 身份的端点不许穿 CLI 面容：那是半套伪装，反而更可疑。
		face = ""
	}

	// This leg has no relayAttempt, so it must stamp the CLI face itself: a channel that
	// presents a CLI identity has to keep that identity's handshake here too, or the raw
	// path would leak a stock Go ClientHello on exactly the requests it exists to serve.
	if face != "" {
		req = req.WithContext(client.WithTLSFace(req.Context(), face))
	}
	httpClient, err := helper.ChannelHttpClientContext(req.Context(), channel)
	if err != nil {
		discardRawAttemptBodyLog(attemptBodyLog)
		return 0, false, nil, "", "", err
	}

	// Keep a streaming downstream client alive while this attempt waits for the upstream
	// first byte: the codex /responses raw path has no relayAttempt, so use the context-only
	// keepalive. It only writes ignorable ":\n\n" comments downstream (never touches the
	// upstream request/fingerprint), and stop() joins the goroutine before proxySSEWithOptions
	// starts writing, so there is no race on c.Writer. Comments do not commit real content,
	// so a pre-content upstream failure below can still fail over (see the `written`-gated
	// guards in the caller).
	finish, err := beginStandaloneSend(req, channel.ID, options.dispatchModel(actualModel, isMultipart, jsonPayload), gateTicket)
	if err != nil {
		discardRawAttemptBodyLog(attemptBodyLog)
		return 0, false, nil, "", "", err
	}
	commitRawAttemptBodyLog(bodyLog, attemptBodyLog)
	defer finish()
	var stopFirstByteKeepalive func()
	// Scope the keepalive to responses-family SSE streaming ONLY:
	//   - !BinaryResponse: never inject ":\n\n" into a non-SSE (audio/binary) body.
	//   - isResponsesInboundPath: keep the "committed but only comments" state to the one
	//     protocol whose all-channels-failed path emits an in-band SSE error
	//     (writeResponsesFailedSSE). A committed non-responses stream (e.g. /v1/completions)
	//     would otherwise be left with only comments + EOF and no error event.
	if stream && !options.BinaryResponse && isResponsesInboundPath(c.Request.URL.Path) {
		stopFirstByteKeepalive = startDownstreamFirstByteKeepalive(ctx, c)
	}
	rawTurnScope, rawTurnScopeOK := rawCodexTurnStateScope(c, jsonPayload, channel, channelKeyID, channelKey, metrics, clientSessionKey, options, parsedURL.String())
	applyRawCodexTurnStateHeader(req, rawTurnScope, rawTurnScopeOK)
	debugCall := debugBegin(req)
	// 字节出门口：URL/body/头与 HTTP client 都已构造成功（包括上面的 TLS 面容与首字节
	// keepalive），下面只会走到真实 Do。封口后 RPM/TPM 名额不再退还（feat/rpm-tpm 口径：
	// 上游 4xx/5xx/超时都算一次）；上面任一本地失败都是零字节出门，票留给调用方 Release 退还。
	// 响应体由下面的 defer respUp.Body.Close() 关闭，并发位在本次尝试返回（流已读完）后归还。
	respUp, err := helper.DoPreserveMethodRedirect(httpClient, req)
	debugCall.end(req, respUp, err)
	stagedTurnState := ""
	if respUp != nil {
		stagedTurnState = strings.TrimSpace(respUp.Header.Get(codexTurnStateHeader))
	}
	if rawTurnScopeOK && stagedTurnState != "" {
		defer func() {
			if err == nil {
				codexTurnStateCommit(rawTurnScope, stagedTurnState)
			}
		}()
	}
	if stopFirstByteKeepalive != nil {
		stopFirstByteKeepalive()
	}
	if err != nil {
		return 0, false, nil, "", "", fmt.Errorf("failed to send request: %w", err)
	}
	defer respUp.Body.Close()

	upstreamCT = respUp.Header.Get("Content-Type")
	if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(respUp.Body, upstreamErrorBodyLimit))
		debugCall.errorBody(b)
		upErr := newUpstreamError(respUp.StatusCode, b)
		log.Warnf("raw protocol upstream returned non-2xx: protocol=%s status=%d code=%s strategy=%s", options.Name, upErr.StatusCode(), upErr.ErrorCode(), upErr.Strategy())
		return respUp.StatusCode, false, nil, upstreamCT, "", upErr
	}

	var requestModel string
	if metrics != nil {
		requestModel = metrics.RequestModel
		if !rawCompact {
			bindPassthroughIdentity(c, metrics.RequestModel, &metrics.passthroughIdentityEvidence)
		}
	}
	if stream {
		tracker := &rawStreamDeliveryTracker{metrics: metrics}
		u, w, responseID, err := proxySSEWithOptions(ctx, c, respUp, firstTokenTimeOutSec, tracker, proxySSEOptions{
			ScanAllData:             true,
			CaptureResponsesID:      isResponsesCompactRawProtocol(options),
			StopOnResponsesTerminal: isResponsesCompactRawProtocol(options),
			// Fusion 预审第 4 条（用户 11-28 15:32）：raw 共用同一读取器，上游错误帧
			// （含无 event:error 的多行错误 JSON）也必须按完整帧识别，客户端只拿到
			// clientSafeUpstreamMessage 打码后的一句，原文只进内部日志。
			RedactUpstreamErrorEvents: true,
			ClientSafeSecrets:         attemptSecretValues(channel, channelKey),
			AuditSecrets:              attemptAuditSecrets(channel, channelKey),
			RequestModel:              requestModel,
			Terms:                     appendAttemptTerms(nil, channel, requestModel, actualModel),
		})
		// Separate "downstream committed / non-retryable" from "real model content
		// delivered / billable". A gateway safe error frame or sanitized response.failed
		// terminal commits the stream (must not fail over) but is not model content:
		// an error-only first frame must never bill its usage. Keepalive comments set
		// Written() but neither flag, so a slow-then-empty upstream still fails over.
		if err != nil && !tracker.realContent {
			u = nil
		}
		committed := w && (tracker.realContent || tracker.committed)
		return respUp.StatusCode, committed, u, upstreamCT, responseID, err
	}
	if options.BinaryResponse {
		if metrics != nil {
			metrics.OpaqueResponse = true
		}
		u, w, err := proxyOpaqueResponse(c, respUp)
		return respUp.StatusCode, w, u, upstreamCT, "", err
	}
	if isResponsesCompactRawProtocol(options) {
		u, w, responseID, err := proxyNonStreamWithResponseIDT2(c, respUp)
		return respUp.StatusCode, w, u, upstreamCT, responseID, err
	}
	u, w, err := proxyNonStreamT2(c, respUp)
	return respUp.StatusCode, w, u, upstreamCT, "", err
}

// The provider replied, but its body could not be safely delivered. This is an
// upstream failure, not bad client input. Never retry after this terminal decision.
func writeRawIdentityFailure(c *gin.Context, m *rawProtocolRelayMetrics) {
	code, message := "upstream_error", "invalid upstream response"
	if unifiedPublicErrors() {
		id := formatRelayRequestID(m.LogID)
		status, typ, publicCode, publicMessage := publicFailureProjection(id)
		m.setPublicError(status, publicCode)
		if !c.Writer.Written() {
			writePublicRequestIDHeader(c, id)
			resp.OpenAIError(c, status, typ, publicCode, publicMessage)
			return
		}
		code, message = publicCode, publicMessage
	} else if !c.Writer.Written() {
		resp.Error(c, http.StatusBadGateway, message)
		return
	}
	if isResponsesInboundPath(c.Request.URL.Path) {
		writeResponsesFailedSSE(c, m.RequestModel, code, message)
	}
}

func newRawAttemptBodyLog(sink *upstreamBodyLog) *upstreamBodyLog {
	if sink == nil {
		return nil
	}
	return &upstreamBodyLog{archive: sink.archive}
}

func discardRawAttemptBodyLog(staged *upstreamBodyLog) {
	if staged == nil {
		return
	}
	if len(staged.upstreamImageHashes) > 0 {
		releaseArchiveTokens(staged.upstreamImageHashes)
		staged.upstreamImageHashes = nil
	}
	staged.upstreamRequestBody = ""
}

func commitRawAttemptBodyLog(sink, staged *upstreamBodyLog) {
	if sink == nil || staged == nil {
		return
	}
	if staged.upstreamRequestBody == "" && len(staged.upstreamImageHashes) == 0 {
		discardRawAttemptBodyLog(staged)
		return
	}
	if sink.archive.logID == 0 {
		releaseArchiveTokens(sink.upstreamImageHashes)
	}
	sink.upstreamRequestBody = staged.upstreamRequestBody
	sink.upstreamImageHashes = staged.upstreamImageHashes
	if !sink.archive.snapshotted && staged.archive.snapshotted {
		sink.archive.snapshotted = true
		sink.archive.policy = staged.archive.policy
	}
	if sink.archive.lifecycle == nil && staged.archive.lifecycle != nil {
		sink.archive.lifecycle = staged.archive.lifecycle
	}
	staged.upstreamRequestBody = ""
	staged.upstreamImageHashes = nil
}

func mergeRequestQuery(parsedURL *url.URL, requestQuery url.Values) {
	if parsedURL == nil || len(requestQuery) == 0 {
		return
	}
	q := parsedURL.Query()
	for k, values := range requestQuery {
		for _, v := range values {
			q.Add(k, v)
		}
	}
	parsedURL.RawQuery = q.Encode()
}

func proxyOpaqueResponse(c *gin.Context, respUp *http.Response) (*imagesUsage, bool, error) {
	if identityJSONContentType(respUp.Header.Get("Content-Type")) && respUp.Header.Get("Content-Type") != "" {
		return proxyNonStreamT2(c, respUp)
	}
	ct := respUp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}
	c.Header("Content-Type", safeDownstreamContentType(ct))
	c.Status(respUp.StatusCode)
	_, err := io.Copy(c.Writer, respUp.Body)
	return nil, c.Writer.Written(), err
}
