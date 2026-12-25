package relay

import (
	"context"
	"fmt"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/helper"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// copyHeaders 复制请求头，过滤 hop-by-hop 头
func (ra *relayAttempt) copyHeaders(outboundRequest *http.Request) {
	if ra.rawResponsesPassthroughActive() {
		ra.applyRawResponsesPassthroughHeaders(outboundRequest)
		return
	}
	cliShapedCaller := clientIsCLIShaped(ra.c.Request)
	transparent := transparentResponsesHeaderMode(ra.channel)
	allowCodexBusiness := responsesCodexHeaderChannel(ra.channel) && transparent
	for key, values := range ra.c.Request.Header {
		if !shouldForwardClientHeaderForRequest(key, cliShapedCaller, allowCodexBusiness, transparent) {
			continue
		}
		if strings.EqualFold(key, "Accept") && strings.TrimSpace(outboundRequest.Header.Get("Accept")) != "" {
			continue
		}
		if len(values) == 0 {
			continue
		}
		// Replace any adapter-set value for this name, but keep every allowed
		// client value in wire order instead of Set-in-a-loop dropping all but the last.
		outboundRequest.Header.Del(key)
		for _, value := range values {
			outboundRequest.Header.Add(key, value)
		}
	}
	ra.applyHeaderDefaults(outboundRequest)
}

// enforceCodexNoAcceptEncoding strips Accept-Encoding from a codex-identity outbound.
// Genuine Codex CLI (reqwest) sends none. codexIdentityActive covers Responses
// channels and Chat channels with cloak.shape=codex. Claude shape and generic chat
// are left untouched (claude legitimately advertises `gzip, deflate, br, zstd`).
func enforceCodexNoAcceptEncoding(channel *dbmodel.Channel, header http.Header) {
	if header == nil || !codexIdentityActive(channel) {
		return
	}
	header.Del("Accept-Encoding")
}

// sendRequest 发送 HTTP 请求
// lowercaseAnthropicCLIHeaderNames 把四个 anthropic 系头名改回真 CLI 线上用的全小写。
// 实测(2026-10-10, 22 份配对抓包, 按腿分组): 真 CLI 直连 sent `anthropic-beta` /
// `anthropic-version` / `anthropic-dangerous-direct-browser-access` / `x-app` 全小写 9/9,
// 而我们的出站是 `Anthropic-Beta` / `Anthropic-Version` / `Anthropic-Dangerous-...` / `X-App` 8/8
// —— 上游可识别的非 CLI 特征(node/undici 线上就是小写, Go 的 http.Header.Set 会把头名规范化成
// 首字母大写)。只有直接写 map 键能绕过规范化, 所以放在**真正发出前的最后一步**: 上游逻辑里按规范名
// 读这些头的地方(Header.Get 走规范名)不受影响。
func lowercaseAnthropicCLIHeaderNames(h http.Header) {
	// X-Stainless-OS: 真 CLI 抓包里是 `X-Stainless-OS`(OS 全大写), 而 Go 的规范化产出
	// `X-Stainless-Os` —— 实测 21 份真 CLI 抓包 21/21 都是 `X-Stainless-OS`。这个头不在下面的
	// 小写名单里(它整体是规范大写), 单独按键名精确重写。
	if values, ok := h["X-Stainless-Os"]; ok && len(values) > 0 {
		delete(h, "X-Stainless-Os")
		h["X-Stainless-OS"] = append(h["X-Stainless-OS"], values...)
	}
	for _, wire := range []string{
		"anthropic-beta",
		"anthropic-version",
		"anthropic-dangerous-direct-browser-access",
		"x-app",
	} {
		canonical := textproto.CanonicalMIMEHeaderKey(wire)
		values, ok := h[canonical]
		if !ok || len(values) == 0 {
			continue
		}
		delete(h, canonical)
		h[wire] = append(h[wire], values...)
	}
}

// embeddingRequest 报告这次尝试是不是嵌入流量；nil 安全的版本。
func (ra *relayAttempt) embeddingRequest() bool {
	if ra == nil || ra.relayRequest == nil {
		return false
	}
	req := ra.internalRequest
	return req != nil && req.IsEmbeddingRequest()
}

// outboundTLSFace 返回这条出站请求该戴的 TLS 面容；空 = 走路径默认。
//
// 这是「本次出站戴什么握手身份」的**唯一判定点**。之所以抽成函数而不是在
// sendRequest 里就地判断：判定规则有两个例外来源（渠道类型 + 流量类型），
// 散在调用点里就没人能一眼看出它们是否都生效 —— 而这里恰好出过事：
// header 那条路已经为嵌入流量提前 return 了，TLS 这条路却没有，
// 于是同一条嵌入请求出现「头是通用的、握手指纹是 claude CLI」的分裂形态。
//
// 🔴 嵌入流量不戴任何 CLI 面容：嵌入没有 CLI 可言。改动前
// Anthropic/Responses 类渠道根本接不到嵌入请求（EmbeddingChannelTypes 只有
// type 5），能力位放开后它们能接到了，这个例外才变得必须显式写出来。
// 只隔离 header 等于没隔离 —— 上游识别客户端靠的是握手那一层。
func (ra *relayAttempt) outboundTLSFace() string {
	if ra == nil {
		return ""
	}
	if ra.embeddingRequest() {
		return ""
	}
	return channelTLSFace(ra.channel)
}

// sendRequestObserved 是 sendRequest 外面的一层观察：调试模式下发之前只记时间，
// 发完再只读地看一眼请求头/响应头。sendRequest 本身一个字节不改；
// 关闭时 call == nil，两个钩子立即返回。
func (ra *relayAttempt) sendRequestObserved(req *http.Request) (*http.Response, error) {
	call := ra.debugBeginCall()
	resp, err := ra.sendRequest(req)
	ra.debugEndCall(call, req, resp, err)
	return resp, err
}

// dispatchUpstream 是唯一真正把请求发往上游的地方：先打点「发包时刻」，再发出去。
//
// 渠道等待时间的记账起点就是这一刻（metrics.markAttemptDispatch）。普通链（forward）
// 和竞速 contender（race.go）都经由 sendRequestObserved -> sendRequest -> 这里这一个
// 出口发包，所以打点下沉到底层的发包点：谁走这条路都自动有正确的起点，上层不必自己
// 记时刻，也不会记两次（markAttemptDispatch 幂等，同一次尝试里换适配器重发只认第一次）。
// 同一时刻也填 diagnostic 的 RequestSentTime，二者共用一次 time.Now。
//
// 为什么不打在 sendRequestObserved 的入口：sendRequest 里先要建 HTTP 客户端
// （prepareOutboundHTTPClient：TLS 面、系统/渠道代理、uTLS），那段同样是本地准备，
// 不是在等渠道，不能算进 wait_time。所以打点紧贴真正发出的那一次 Do。
func (ra *relayAttempt) dispatchUpstream(httpClient *http.Client, req *http.Request) (*http.Response, error) {
	if err := admitRaceDispatch(req); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	// metrics 是嵌入的 *relayRequest 上的字段：relayRequest 为 nil 时读 ra.metrics 本身
	// 就是一次空指针解引用 —— 连 `ra.metrics != nil` 这个判空写法都会崩（envelope-only
	// 的探针 / 单测夹具只建 attempt、不建 relayRequest，见 upstream_header_timeout_test.go）。
	// 所以先挡 relayRequest，再挡 metrics；生产路径三处构造都带了 relayRequest，不受影响。
	if ra != nil && ra.relayRequest != nil && ra.metrics != nil {
		sentAt := time.Now()
		ra.metrics.RequestSentTime = sentAt
		ra.metrics.markAttemptDispatch(sentAt)
		// 真的要把包发出去了：缓冲的出站摘要此刻才成为「实际发送事实」。
		if req.Context().Err() == nil {
			ra.metrics.commitOutboundCacheSummary()
		}
	}
	ra.applyCodexTurnStateHeader(req)
	var (
		resp *http.Response
		err  error
	)
	if sc := creativeScope(relayAttemptGin(ra)); sc != nil {
		resp, err = sc.do(httpClient, req)
	} else {
		resp, err = helper.DoPreserveMethodRedirect(httpClient, req)
	}
	ra.stageCodexTurnStateFromResponse(resp)
	return resp, err
}

// sealGateTicket 在**实际发送层**封口本次尝试的渠道闸门票（字节即将出门）。
//
// 票的所有者是 attempt（见 relayAttempt.gateTicket）：准入在 attempt()／race.go 的 contender
// goroutine 里做，封口必须发生在本地 URL/body/头/HTTP client 全部构造成功、紧贴真实 Do 之前，
// 而不是在拿到票之后、还没做任何本地准备就提前封。只有这样，本地构造/准备失败（零字节出门）
// 的票才会保持未封口，由收尾的 Release 按 seq 把 RPM/TPM 预占精确退还。
//
// 幂等：GateAdmission.Seal 本身幂等，所以同一 attempt 里的 goto 重发（换适配器）不会重复记帐。
// nil 安全：没有票（渠道 ID 无效/闸门不接管）或 ra 为 nil 时直接返回。
func (ra *relayAttempt) sealGateTicket() {
	if ra == nil || ra.gateTicket == nil {
		return
	}
	ra.gateTicket.Seal()
}

// sealGateAdmissionBeforeSend 是**没有 relayAttempt 的发送点**（raw 协议、同步图片、
// Gemini 图片适配、渠道图片检测、后台异步图片）的统一封口助手。
//
// 这些路径的票由各自的循环/执行器持有（准入在循环里做，并发位由收尾的 defer Release
// 归还），但封口必须发生在本地 URL/body/头/HTTP client 全部构造成功、紧贴真实 Do 之前：
// 一拿到票就封的话，本地构造失败（渠道配错、marshal 失败、client 建不出来）也会被记成
// 一次上游尝试，RPM/TPM 白扣。
//
// 与 relayAttempt.sendRequest 同一口径：req 的 context 已经结束（客户端断开／整次请求
// 到点／后台任务超时）时一个字节也发不出去，票留在未封口，由 Release 按 seq 退还预占。
// nil 安全（没有票、渠道 ID 无效、闸门不接管时直接返回）；Seal 幂等（同一张票被重发/
// 换 key 复用也只计一次）。
func sealGateAdmissionBeforeSend(ticket *balancer.GateAdmission, req *http.Request) {
	if ticket == nil || req == nil {
		return
	}
	if req.Context().Err() != nil {
		return
	}
	ticket.Seal()
}

func (ra *relayAttempt) sendRequest(req *http.Request) (*http.Response, error) {
	req, httpClient, err := prepareOutboundHTTPClient(req, ra.channel, ra.outboundTLSFace())
	if err != nil {
		ra.warnTransportFailure(log.Warnf, "failed to get http client", err)
		return nil, err
	}
	// 字节出门口：URL/body/头部与 HTTP client 都已构造成功，下面两条分支只会走到真实 Do。
	// 在此封口后 RPM/TPM 名额不再退还（feat/rpm-tpm 口径，成败/超时都计数）；上面
	// prepareOutboundHTTPClient 失败时票仍未封口，收尾的 Release 会退还预占。
	// 唯一要拦在封口之前的是「已经取消」：上下文已经结束（客户端断开／整次请求到点）时
	// Do 一个字节也发不出去，票留在未封口，Release 按 seq 退还 RPM/TPM 预占。
	if sc := creativeScope(relayAttemptGin(ra)); sc != nil {
		if err := sc.admit(ra, req, httpClient); err != nil {
			return nil, err
		}
	}
	if err := ra.authorizePreparedRequest(req); err != nil {
		return nil, err
	}
	if req.Context().Err() == nil {
		ra.sealGateTicket()
	}

	// 只给"等上游下发响应头"这一段加预算（默认 0 = 不启用，旧行为不变）。
	// 为什么需要：首内容守卫是在拿到响应头之后才起表的，所以"上游收下请求却一直
	// 不下发响应头"这一档此前没有任何东西兜底（隔离实例实测：设了 10s 仍挂满 60s）。
	// 作用范围严格限定在响应头：拿到头就停表，正文 SSE 继续用原 context 读，绝不被
	// 这个预算掐断；计时器只在我们这一侧，出站字节一个不改。
	// 预算触发就是一次普通的"这次尝试失败"：按 504 计入渠道健康、按既有规则换家并进入
	// 自动救援，因此救援能力不被削弱。
	if budget := internalTestExtraTimeoutBudget(relayAttemptGin(ra), req.Context(), currentUpstreamHeaderTimeout()); budget > 0 {
		ctx, cancel := context.WithCancel(req.Context())
		timer := time.AfterFunc(budget, cancel)
		response, err := ra.dispatchUpstream(httpClient, req.WithContext(ctx))
		if timer.Stop() {
			// 响应头按时到达。这里刻意不调用 cancel：该 context 还要供正文流式读取
			// 使用，等父 context（本次客户端请求）结束时自然释放。
			return response, err
		}
		// 预算已经触发：cancel 已执行或即将执行，这个 context 必然被取消，因此即使拿回了
		// 响应（Stop 与回调之间的竞态窗口），它的正文也已经不可信——读它只会得到
		// context canceled。这一档统一判定为"本次尝试失败"，绝不带着一个将死的 context
		// 返回成功头，否则调用方会拿到一个必然中断的流。
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		if req.Context().Err() != nil {
			// 整次请求先结束（客户端取消/超时）：保留既有取消归因，不能被误记成上游沉默，
			// 否则会污染渠道健康统计、把客户端的问题算到上游头上。
			if err == nil {
				err = context.Canceled
			}
			return nil, err
		}
		log.Warnf("upstream header timeout (%s), switching channel", budget)
		return nil, &localRelayError{
			status:   http.StatusGatewayTimeout,
			code:     "moxia_upstream_header_timeout",
			strategy: "upstream_header_timeout;upstream_forwarded=true",
			message:  fmt.Sprintf("upstream did not send response headers within %s", budget),
		}
	}

	response, err := ra.dispatchUpstream(httpClient, req)
	if err != nil {
		ra.warnTransportFailure(log.Warnf, "failed to send request", err)
		return nil, err
	}
	if response == nil || response.Body == nil {
		// C11 defensive guard: the redirect-preserving client should never return a
		// success without a body, but callers read response.Body directly (and the
		// deferred Close below would nil-panic) — fail this attempt instead.
		return nil, fmt.Errorf("upstream returned no response body")
	}

	return response, nil
}
