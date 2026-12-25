package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/helper"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

func parseJSONModelAndStream(bc *bodycache.BodyCache) (payload map[string]any, modelName string, stream bool, err error) {
	r, err := bc.NewReader()
	if err != nil {
		return nil, "", false, err
	}
	defer r.Close()

	body, err := io.ReadAll(r)
	if err != nil {
		return nil, "", false, err
	}
	return parseJSONModelAndStreamBytes(body)
}

// parseJSONModelAndStreamBytes 是 parseJSONModelAndStream 的按字节版本。
//
// 拆出来只为让异步图片任务（relay/images_async.go）能用**同一套**解析规则校验
// 它已经读进内存的 body：异步路径把 body 整段存进 image_tasks.request_body，
// 没有 bodycache 可用。两份实现会漂——所以这里只留一份，另一份只是取字节的外壳。
func parseJSONModelAndStreamBytes(body []byte) (payload map[string]any, modelName string, stream bool, err error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, "", false, errors.New("empty body")
	}

	// UseNumber（P2-8）：seed 这类大整数一旦解成 float64 就丢精度，再 marshal 回去
	// 已不是客户端发来的那个数。保留字面量，原样转发给上游。
	var m map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&m); err != nil {
		return nil, "", false, errors.New("invalid json")
	}
	// 与 json.Unmarshal 同一严格度：尾随多余内容仍是非法 JSON。
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, "", false, errors.New("invalid json")
	}

	rawModel, ok := m["model"]
	if !ok {
		return nil, "", false, errors.New("model is required")
	}
	modelStr, ok := rawModel.(string)
	if !ok || strings.TrimSpace(modelStr) == "" {
		return nil, "", false, errors.New("model is required")
	}

	stream = false
	if v, ok := m["stream"]; ok {
		switch vv := v.(type) {
		case bool:
			stream = vv
		case string:
			stream = strings.EqualFold(strings.TrimSpace(vv), "true")
		case float64:
			stream = vv != 0
		case json.Number:
			if parsed, err := vv.Int64(); err == nil {
				stream = parsed != 0
			}
		}
	}

	// 出站 n 上限（P2-6）：非法/超上限在这里就 400，不走到选路与计费。
	if err := validateImagesJSONCount(m); err != nil {
		return nil, "", false, err
	}

	if isGPTImageTarget(modelStr) {
		if err := validateGPTImageOptions(m); err != nil {
			return nil, "", false, err
		}
	}
	return m, strings.TrimSpace(modelStr), stream, nil
}

func parseMultipartModelAndStream(bc *bodycache.BodyCache, boundary string) (modelName string, stream bool, err error) {
	r, err := bc.NewReader()
	if err != nil {
		return "", false, err
	}
	defer r.Close()

	mr := multipart.NewReader(r, boundary)

	stream = false
	nValue := ""
	for {
		part, err := mr.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", false, err
		}

		name := part.FormName()
		if name == "" {
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
			continue
		}

		switch name {
		case "model":
			if part.FileName() != "" {
				return "", false, errors.New("model must be a text field, not a file")
			}
			b, _ := io.ReadAll(io.LimitReader(part, 1024))
			modelName = strings.TrimSpace(string(b))
		case "stream":
			b, _ := io.ReadAll(io.LimitReader(part, 16))
			stream = strings.EqualFold(strings.TrimSpace(string(b)), "true")
		case "n":
			b, _ := io.ReadAll(io.LimitReader(part, 32))
			nValue = strings.TrimSpace(string(b))
		default:
			_, _ = io.Copy(io.Discard, part)
		}
		_ = part.Close()
	}

	if strings.TrimSpace(modelName) == "" {
		return "", false, errors.New("model is required")
	}
	// 出站 n 上限（P2-6）：edits/variations 走 multipart，n 也在这里校验。
	if err := validateImagesMultipartCount(nValue); err != nil {
		return "", false, err
	}
	return modelName, stream, nil
}

// imagesAttempt 转发一次图片请求。
//
// 返回值里的 committed 是 **committed 分界**（next-1129b 第 2 件）：这次尝试是否已经把
// 上游的**真内容**写给下游，也就是统一裁判 errorjudge.Evidence.DownstreamCommitted 的
// 唯一来源。口径与主链 relayAttempt.wroteMeaningfulDownstream 一致：
//   - 流式（proxySSE）：第一行上游 SSE 真的落到 c.Writer 才算；注入的 keepalive 注释
//     (":\n\n") 不算内容（下游 writer 已经写不动等于客户端走了，也不重试）；
//   - 非流式（proxyNonStream）：响应体真的写出去字节才算（这条路径没有心跳）。
//
// 上游回过响应、回过字节都不等于提交：上游可能吐了响应头就沉默（首字超时），那正是
// 「可换候选」的窗口。改动前这里直接返回 c.Writer.Written()，把心跳当成熟成提交，
// 于是图片路径永远换不成候选。
//
// gateTicket 是调用方（images.go 选路循环 / images_test_entry.go 逐 key 测试）为本次
// 尝试占到的渠道闸门票：票由调用方持有并在收尾 Release（并发位），本函数只在本地请求
// 构造成功、紧贴真实 Do 之前封口（Seal==字节出门，此后 RPM/TPM 不退）。所以 base_url/
// marshal/请求构造/HTTP client 任一失败都是零字节出门的未封口票，Release 按 seq 退还预占。
func imagesAttempt(
	ctx context.Context,
	endpoint string,
	c *gin.Context,
	bc *bodycache.BodyCache,
	isMultipart bool,
	boundary string,
	jsonPayload map[string]any,
	stream bool,
	channel *model.Channel,
	channelKey string,
	firstTokenTimeOutSec int,
	metrics *imagesRelayMetrics,
	actualModel string,
	gateTicket *balancer.GateAdmission,
) (statusCode int, committed bool, usage *imagesUsage, upstreamCT string, err error) {
	if metrics != nil {
		bindPassthroughIdentity(c, metrics.RequestModel, &metrics.passthroughIdentityEvidence)
	}
	// 构建 URL。Images 是 OpenAI-compatible API，规范化 base URL 时会清理
	// /v1 后缀；这里必须重新补 canonical /v1/images/*，否则规范化后的
	// https://api.openai.com 会被误打到 /images/*。
	// 渠道的 openai_images_path 非空时，用它替换 "/v1/images" 这段前缀（操作段
	// /generations|/edits|/variations 仍保留）；空 = 与改动前逐字节相同。
	targetURL, err := openAIUpstreamURL(channel, channel.GetOpenAIImagesPath(endpoint))
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to build upstream image url: %w", err)
	}
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to parse upstream image url: %w", err)
	}

	var bodyReader io.Reader
	var contentType string
	var outBoundary string

	if isMultipart {
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		contentType = mw.FormDataContentType()
		outBoundary = mw.Boundary()
		bodyReader = pr

		safe.SafeGo("images-multipart-writer", func() {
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
			// 先关闭 multipart.Writer 写入结束 boundary，再关闭 pipe writer
			if err := mw.Close(); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_ = pw.Close()
		})
	} else {
		// JSON：仅改写 model 字段，其余保持不变
		// 注意：每次尝试都重新 marshal 生成 body，确保可重试重建
		if jsonPayload == nil {
			return 0, false, nil, "", errors.New("nil json payload")
		}
		if isGrokImagesModel(actualModel) {
			// Grok image generation has no streaming variant; the normalized
			// payload drops "stream", so the local stream flag must follow suit.
			// Otherwise stream=true would route into proxySSE while the upstream
			// replies with application/json, failing with a non-SSE content-type
			// error instead of returning the image via proxyNonStream.
			jsonPayload = normalizeGrokImagesPayload(jsonPayload)
			stream = false
		}
		if isAgnesImagesModel(actualModel) {
			// Agnes is an OpenAI /v1/images/generations variant that expects
			// response_format/image nested inside extra_body. Reshape a standard
			// inbound payload in place; other fields (size/ratio/n/…) are left as
			// the caller sent them. Streaming is untouched.
			normalizeAgnesImagesPayload(jsonPayload)
		}
		if isGPTImageTarget(actualModel) {
			jsonPayload = maps.Clone(jsonPayload)
			delete(jsonPayload, "response_format")
			if err := validateGPTImageOptions(jsonPayload); err != nil {
				return 0, false, nil, "", err
			}
		}
		jsonPayload["model"] = actualModel
		b, err := json.Marshal(jsonPayload)
		if err != nil {
			return 0, false, nil, "", fmt.Errorf("failed to marshal json: %w", err)
		}
		bodyReader = bytes.NewReader(b)
		contentType = "application/json"
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "", bodyReader)
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to create request: %w", err)
	}
	req.URL = parsedURL
	req.Method = http.MethodPost

	// 真实出站请求体快照（开关关闭时不读 body，零影响）。JSON 按发出去的字节原样记，
	// 内联图片照图片另存规则换成带 id 的占位符；multipart（edits / variations 上传图）
	// 只记摘要，图片存文件、其它二进制只留短占位符。
	if isMultipart {
		captureOutboundMultipartBody(metrics.bodyLog(), bc, boundary, outBoundary, actualModel)
	} else if err := captureOutboundJSONBody(req, metrics.bodyLog()); err != nil {
		return 0, false, nil, "", err
	}

	// Header 透传：复制下游 header，过滤 hop-by-hop 与鉴权相关
	copyHeadersToUpstream(req, c, channel, channelKey, contentType, stream)

	// 发送请求
	httpClient, err := helper.ChannelHttpClient(channel)
	if err != nil {
		return 0, false, nil, "", err
	}

	// 字节出门口：URL/body/头与 HTTP client 都已构造成功，下面只会走到真实 Do。
	// 在此封口后 RPM/TPM 名额不再退还（feat/rpm-tpm 口径：上游 4xx/5xx/超时都算一次）；
	// 上面（含 ChannelHttpClient）任一失败时票仍未封口，调用方的 Release 会退还预占。
	// 响应体由下面的 defer respUp.Body.Close() 关闭，并发位在本次尝试返回（流已读完）后归还。
	finish, err := beginStandaloneSend(req, channel.ID, actualModel, gateTicket)
	if err != nil {
		return 0, false, nil, "", err
	}
	defer finish()
	debugCall := debugBegin(req)
	respUp, err := httpClient.Do(req)
	debugCall.end(req, respUp, err)
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to send request: %w", err)
	}
	defer respUp.Body.Close()

	upstreamCT = respUp.Header.Get("Content-Type")

	// stream=true：逐行解析 event/data/空行边界透传
	if stream {
		if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
			b, _ := io.ReadAll(io.LimitReader(respUp.Body, upstreamErrorBodyLimit))
			debugCall.errorBody(b)
			upErr := newUpstreamError(respUp.StatusCode, b)
			log.Warnf("images upstream returned non-2xx: status=%d, code=%s, strategy=%s", upErr.StatusCode(), upErr.ErrorCode(), upErr.Strategy())
			return respUp.StatusCode, false, nil, upstreamCT, upErr
		}
		commit := &imagesStreamCommit{metrics: metrics}
		// 交付计量（D-IMG-P1-5）：只数真的写到下游的**完整**完成帧（心跳注释、
		// partial 预览帧、非法/截断帧都不算）。计数挂在 writer 上，收尾无论成败都换回原 writer。
		delivery := newImagesSSEDeliveryRecorder(c.Writer)
		c.Writer = delivery
		defer func() { c.Writer = delivery.ResponseWriter }()
		// 带上本次尝试实际用到的敏感原文：上游错误事件回下游前要按这两项做精确替换。
		u, _, err := proxySSE(ctx, c, respUp, firstTokenTimeOutSec, commit, false, attemptSecretValues(channel, channelKey)...)
		if metrics != nil {
			metrics.SetDeliveredImages(delivery.DeliveredImages())
		}
		return respUp.StatusCode, commit.committed, u, upstreamCT, err
	}

	// 非流式：2xx 透传，否则读取限长错误体用于错误信息与重试判定
	if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(respUp.Body, upstreamErrorBodyLimit))
		debugCall.errorBody(b)
		upErr := newUpstreamError(respUp.StatusCode, b)
		log.Warnf("images upstream returned non-2xx: status=%d, code=%s, strategy=%s", upErr.StatusCode(), upErr.ErrorCode(), upErr.Strategy())
		return respUp.StatusCode, false, nil, upstreamCT, upErr
	}

	// 交付计量（P2-6）：整段合法 JSON 里的 data[] 逐项举证（截断/非法/空/错误体都是 0 张）。
	delivery := newImagesJSONDeliveryRecorder(c.Writer)
	c.Writer = delivery
	defer func() { c.Writer = delivery.ResponseWriter }()
	u, w, err := proxyNonStream(c, respUp)
	if metrics != nil {
		metrics.SetDeliveredImages(delivery.DeliveredImages())
	}
	// 非流式没有心跳：响应体真的写出字节（w = c.Writer.Written()）就是提交。
	return respUp.StatusCode, w, u, upstreamCT, err
}

func copyHeadersToUpstream(req *http.Request, c *gin.Context, channel *model.Channel, channelKey string, contentType string, stream bool) {
	cliShapedCaller := clientIsCLIShaped(c.Request)
	pairedOfficial := isPairedOfficialCodexIdentity(c.Request.UserAgent(), c.Request.Header.Get("Originator"))
	transparent := transparentResponsesHeaderModeFor(channel, c.Request.UserAgent(), c.Request.Header.Get("Originator"))
	allowCodexBusiness := responsesCodexHeaderChannel(channel) && (transparent || pairedOfficial)
	for k, values := range c.Request.Header {
		if !shouldForwardClientHeaderForRequest(k, cliShapedCaller, allowCodexBusiness, transparent) {
			continue
		}
		for _, v := range values {
			req.Header.Add(k, v)
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+channelKey)
	if transparent {
		applyTransparentCodexHeaders(req, channel, c.Request.UserAgent(), c.Request.Header.Get("Originator"))
	}

	if len(channel.CustomHeader) > 0 {
		for _, h := range channel.CustomHeader {
			req.Header.Set(h.HeaderKey, h.HeaderValue)
		}
	}
	// The raw/image/video paths have no applyHeaderDefaults, so without this they
	// went out with Go's default http-client UA (a "this is a Go relay" tell).
	// Apply the same unified non-CLI UA the main relay path uses. IfMissing: an
	// operator CustomHeader UA (set just above) wins, and on the /responses/compact
	// codex sub-path the caller force-overrides this with the codex UA afterwards.
	setHeaderIfMissing(req.Header, "User-Agent", genericUAForChannel(channel))
}

func copyMultipartReplaceModel(src io.Reader, boundary string, dst *multipart.Writer, newModel string) error {
	mr := multipart.NewReader(src, boundary)

	for {
		part, err := mr.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}

		if isGPTImageTarget(newModel) && part.FormName() == "response_format" && part.FileName() == "" {
			_ = part.Close()
			continue
		}

		hdr := make(textproto.MIMEHeader, len(part.Header))
		for k, vv := range part.Header {
			cp := make([]string, len(vv))
			copy(cp, vv)
			hdr[k] = cp
		}

		pw, err := dst.CreatePart(hdr)
		if err != nil {
			_ = part.Close()
			return err
		}

		if part.FormName() == "model" && part.FileName() == "" {
			// 丢弃原值，写入替换后的 model（继续复制后续 part）
			_, _ = io.Copy(io.Discard, part)
			_, werr := io.WriteString(pw, newModel)
			_ = part.Close()
			if werr != nil {
				return werr
			}
			continue
		}

		_, err = io.Copy(pw, part)
		_ = part.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
