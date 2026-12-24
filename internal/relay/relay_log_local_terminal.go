package relay

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const firstTokenTimeoutLogCode = "moxia_first_token_timeout"

// channelGateExhaustedError 是「整轮候选都被渠道级硬限流闸门拒、一次上游都没发」
// 的终态。Error() 与历史 fmt.Errorf 文案逐字一致；它只给日志补结构化明细，
// relayErrorDetails / attemptStatusCode / 对外报错投影都不认识它，行为保持不变。
type channelGateExhaustedError struct {
	reason string
}

func (e *channelGateExhaustedError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("channel gate: all candidates busy (%s), no upstream attempt was sent", e.reason)
}

func newChannelGateExhaustedError(reason string) error {
	return &channelGateExhaustedError{reason: reason}
}

// relayLogLocalTerminalDetails 只供管理员日志落库使用：补齐 relayErrorDetails
// 不认识、但管理员需要看到真实原因的本地终态。它不参与客户端响应、统一报错投影、
// 熔断、救援、重试、计费或管理员渠道测试结果。
func relayLogLocalTerminalDetails(err error) (status int, code string, strategy string, ok bool) {
	if err == nil {
		return 0, "", "", false
	}
	var gateErr *channelGateExhaustedError
	if errors.As(err, &gateErr) && gateErr != nil {
		strategy = "channel_gate_exhausted;upstream_forwarded=false"
		if reason := strings.TrimSpace(gateErr.reason); reason != "" {
			strategy = "channel_gate_exhausted;reason=" + reason + ";upstream_forwarded=false"
		}
		return http.StatusTooManyRequests, channelRateLimitedCode, strategy, true
	}
	if isFirstTokenTimeoutError(err) {
		return http.StatusGatewayTimeout, firstTokenTimeoutLogCode, "first_token_timeout;upstream_forwarded=true", true
	}
	return 0, "", "", false
}
