package relay

import (
	"encoding/json"
	"net/url"
	"time"

	"github.com/gorilla/websocket"
)

// grokRealtimeSession 汇总一次会话里计费与日志需要的事实。
type grokRealtimeSession struct {
	Started        time.Time
	Duration       time.Duration
	ClientMessages int64
	UpstreamMsgs   int64
	AudioObserved  bool
	ResponsesDone  int64
	// ResponseTerminal 是会话里**最近一次**回复的业务终态（M1 返工）：成功数结算只认它，
	// 见 requestLimitSuccessTerminal。
	ResponseTerminal grokRealtimeResponseTerminal
	Usage            imagesUsage
	UsageSeen        bool
	CloseCode        int
	CloseSide        string
	CloseText        string
	// Cutoff 非空表示是因为余额 / key 花费上限用完被服务端断开的。
	Cutoff *grokRealtimeCutoff
}

// grokRealtimeResponseTerminal 是实时会话里「一次回复」的业务终态（M1 返工）。
//
// 协议里唯一能证明一次回复真的跑完的帧是 response.done，而且它自己带 response.status
// （completed / failed / cancelled / incomplete）。session.created、session.updated 这类
// 建立帧只证明握手成功，一帧都不证明有哪次回复跑完了；response.failed 则是一次明确的失败
// 终态 —— 它们后面再跟一个 1000/1001 正常关闭，也改不了这次会话没有成功终态的事实。
// 终态口径与 responses 家族的 responsesSSEFailedPayload/responsesSSETerminalPayload 对齐
// （incomplete 属于「截断收尾」，不算跑完）。
type grokRealtimeResponseTerminal int

const (
	// grokRealtimeResponseNone：会话里一次回复都没结束过（只握手、只发帧就断）。
	grokRealtimeResponseNone grokRealtimeResponseTerminal = iota
	// grokRealtimeResponseCompleted：最近一次回复以 completed 收场。
	grokRealtimeResponseCompleted
	// grokRealtimeResponseUnsuccessful：最近一次回复是 failed / cancelled / incomplete。
	grokRealtimeResponseUnsuccessful
)

func (t grokRealtimeResponseTerminal) String() string {
	switch t {
	case grokRealtimeResponseCompleted:
		return "completed"
	case grokRealtimeResponseUnsuccessful:
		return "unsuccessful"
	default:
		return "none"
	}
}

// requestLimitSuccessTerminal 报告这次实时会话是否以「正常终态」结束，供「用户×方案」
// 成功数结算（M1，next-1130）用。
//
// 口径（M1 返工后）：业务终态只认 response.done —— 必须**真的观察到一次以 completed 收场
// 的回复**（会话里最近一次回复的终态就是它），同时对端用正常关闭码（1000 正常关闭 /
// 1001 对端离开）收场、服务端也没有因为它自己的原因（余额或 Key 花费上限用完，即 Cutoff）
// 断开，才算成功。
//
// 只看「收到过帧 + 正常关闭」是不够的（返工前的反例）：
//   - 只收到 session.created（或任何建立帧/心跳）就关：一次回复都没跑完，不算成功；
//   - response.failed（或 status=failed/cancelled/incomplete 的 response.done）之后再以
//     1000/1001 正常关闭：正常关闭码只说明双方收场干净，不说明业务成功，不算成功；
//   - 服务端 cutoff：会话是被我们打断的，不是“正常完成”；
//   - 1005/1006 这类“没有关闭帧就消失”（对端崩溃、断网、TCP 被断）：协议失败；
//   - 其它非正常关闭码。
//
// 反向冗余：一次会话里先有 cancelled/incomplete（比如用户打断）再有一次 completed 收场，
// 按「最近一次终态」算成功 —— 打断是实时语音的常态，不该把整场会话判成失败。
func (s *grokRealtimeSession) requestLimitSuccessTerminal() bool {
	if s == nil || s.Cutoff != nil {
		return false
	}
	if s.ResponseTerminal != grokRealtimeResponseCompleted {
		return false
	}
	switch s.CloseCode {
	case websocket.CloseNormalClosure, websocket.CloseGoingAway:
	default:
		return false
	}
	return true
}

func (s *grokRealtimeSession) logContent() string {
	type sessionLog struct {
		Protocol         string       `json:"protocol"`
		DurationMS       int64        `json:"duration_ms"`
		ClientMessages   int64        `json:"client_messages"`
		UpstreamMessage  int64        `json:"upstream_messages"`
		ResponsesDone    int64        `json:"responses_done"`
		ResponseTerminal string       `json:"response_terminal"`
		AudioObserved    bool         `json:"audio_observed"`
		Usage            *imagesUsage `json:"usage,omitempty"`
		ClosedBy         string       `json:"closed_by,omitempty"`
		CloseCode        int          `json:"close_code,omitempty"`
		CloseReason      string       `json:"close_reason,omitempty"`
		CutoffCode       string       `json:"cutoff,omitempty"`
		Note             string       `json:"note"`
	}
	obj := sessionLog{
		Protocol:         grokRealtimeProtocol,
		DurationMS:       s.Duration.Milliseconds(),
		ClientMessages:   s.ClientMessages,
		UpstreamMessage:  s.UpstreamMsgs,
		ResponsesDone:    s.ResponsesDone,
		ResponseTerminal: s.ResponseTerminal.String(),
		AudioObserved:    s.AudioObserved,
		ClosedBy:         s.CloseSide,
		CloseCode:        s.CloseCode,
		CloseReason:      truncateString(s.CloseText, 256), // pack-1128：关闭帧文本原样保留
		Note:             "realtime events and audio omitted for storage",
	}
	if s.UsageSeen {
		u := s.Usage
		obj.Usage = &u
	}
	if s.Cutoff != nil {
		obj.CutoffCode = s.Cutoff.Code
	}
	b, _ := json.Marshal(obj)
	return string(b)
}

func grokRealtimeRequestLog(requestModel string, query url.Values) string {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	b, _ := json.Marshal(map[string]any{
		"protocol":  grokRealtimeProtocol,
		"transport": "websocket",
		"model":     requestModel,
		"query":     q.Encode(),
	})
	return string(b)
}
