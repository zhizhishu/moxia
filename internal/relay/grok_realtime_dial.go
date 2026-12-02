package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/zhizhishu/octopus/internal/helper"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
	"github.com/zhizhishu/octopus/internal/utils/xurl"
)

// grokRealtimeAllowsChannel：OpenAI 线协议的渠道（xAI 本身就是 OpenAI 兼容 base URL）。
// 自定义完整 URL 的 chat 渠道没有 base URL 可拼 /v1/realtime；embedding 渠道不承接对话。
func grokRealtimeAllowsChannel(channelType outbound.OutboundType) bool {
	switch channelType {
	case outbound.OutboundTypeOpenAIChat, outbound.OutboundTypeOpenAIResponse:
		return true
	default:
		return false
	}
}

// grokRealtimeTargetURL 把渠道 base URL 拼成 ws(s)://…/v1/realtime，并带上 model 与客户端其余查询参数
// （例如 xAI 会话续接用的 conversation_id）。
func grokRealtimeTargetURL(channel *model.Channel, upstreamModel string, clientQuery url.Values) (string, error) {
	httpURL, err := xurl.JoinOpenAIPath(channel.GetBaseUrl(), "/v1/realtime")
	if err != nil {
		return "", err
	}
	u, err := url.Parse(httpURL)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("unsupported base url scheme %q for realtime", u.Scheme)
	}
	q := u.Query()
	for k, values := range clientQuery {
		if strings.EqualFold(k, "model") {
			continue
		}
		for _, v := range values {
			q.Add(k, v)
		}
	}
	q.Set("model", upstreamModel)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// dialGrokRealtimeUpstream 构造并发出上游 WS 握手。gateTicket 是调用方持有的渠道闸门票：
// 封口点就在这里、紧贴真实 DialContext（握手成败/立刻断开都算一次上游尝试）；构造失败或
// 拨号前 ctx 已结束时不封口，由调用方的 Release 按 seq 退还 RPM/TPM 预占。
func dialGrokRealtimeUpstream(ctx context.Context, c *gin.Context, channel *model.Channel, channelKey string, upstreamModel string, gateTicket *balancer.GateAdmission) (*websocket.Conn, int, error) {
	target, err := grokRealtimeTargetURL(channel, upstreamModel, c.Request.URL.Query())
	if err != nil {
		return nil, 0, fmt.Errorf("failed to build realtime url: %w", err)
	}
	proxyURL, err := helper.ChannelProxyURL(channel)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to resolve channel proxy: %w", err)
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+channelKey)
	for _, h := range channel.CustomHeader {
		if grokRealtimeHandshakeHeader(h.HeaderKey) {
			continue
		}
		header.Set(h.HeaderKey, h.HeaderValue)
	}
	if header.Get("User-Agent") == "" {
		header.Set("User-Agent", genericUAForChannel(channel))
	}
	dialCtx, cancel := context.WithTimeout(ctx, grokRealtimeDialTimeout)
	defer cancel()
	dialer := grokRealtimeDialer(proxyURL)
	// 字节出门口（dial 即上行）：握手 URL/查询参数、鉴权与自定义头、代理、拨号超时都已构造完，
	// 剩下这一下就是真实握手。封口后名额不退（feat/rpm-tpm，握手成败/立刻断开都算一次尝试）；
	// dialCtx 已经结束（客户端断开/整次请求到点/拨号预算已过）时一个字节也发不出去，票留在
	// 未封口，由调用方收尾的 Release 按 seq 退还 RPM/TPM 预占。nil 票（闸门不接管）是空操作。
	if dialCtx.Err() == nil {
		gateTicket.Seal()
	}
	conn, httpResp, err := dialer.DialContext(dialCtx, target, header)
	if err != nil {
		if httpResp != nil {
			body := []byte(nil)
			if httpResp.Body != nil {
				body, _ = io.ReadAll(io.LimitReader(httpResp.Body, upstreamErrorBodyLimit))
				_ = httpResp.Body.Close()
			}
			if httpResp.StatusCode >= 400 {
				return nil, httpResp.StatusCode, newUpstreamError(httpResp.StatusCode, body)
			}
			return nil, httpResp.StatusCode, fmt.Errorf("realtime upstream handshake failed (status %d): %w", httpResp.StatusCode, err)
		}
		return nil, 0, fmt.Errorf("realtime upstream dial failed: %w", err)
	}
	conn.SetReadLimit(grokRealtimeReadLimit)
	return conn, http.StatusSwitchingProtocols, nil
}

// grokRealtimeHandshakeHeader：这些头由拨号器自己生成，渠道自定义头里出现会让 gorilla 直接报错。
func grokRealtimeHandshakeHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "upgrade", "connection", "sec-websocket-key", "sec-websocket-version",
		"sec-websocket-extensions", "sec-websocket-protocol", "host", "content-length":
		return true
	}
	return false
}

// grokRealtimeUpgrader 回一个客户端提出过的子协议（浏览器发了子协议、服务端却不回，
// 握手会被浏览器判失败）。优先 "realtime"（OpenAI SDK / new-api 口径）；
// 只发了带 key 的那一个（xAI 浏览器写法 xai-client-secret.<token>）时就回它本身。
func grokRealtimeUpgrader(r *http.Request) *websocket.Upgrader {
	offered := websocket.Subprotocols(r)
	var chosen []string
	for _, p := range offered {
		if p == "realtime" {
			chosen = []string{p}
			break
		}
	}
	if chosen == nil && len(offered) > 0 {
		chosen = []string{offered[0]}
	}
	return &websocket.Upgrader{
		ReadBufferSize:  32 << 10,
		WriteBufferSize: 32 << 10,
		Subprotocols:    chosen,
		// 与 new-api 一致不校验 Origin：鉴权靠 API key，不靠 cookie，跨站页面拿不到用户的 key。
		CheckOrigin: func(*http.Request) bool { return true },
	}
}
