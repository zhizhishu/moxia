package relay

import (
	"sync"
	"time"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// 进行中请求的「输出 token / 首字」实时进度。
//
// 三条硬规矩（改这里之前先读一遍）：
//  1. **只读观测**：这些计数器永远不回写 RelayMetrics/Stats/quota/日志。计费仍以落库
//     usage 为准（metrics_log.go / metrics_persist.go），实时数字只是给管理员看
//     「这条请求是不是在动、动了多少」，绝不会因为估算而多扣一分钱。
//  2. **热路径不拿全局锁**：每个 chunk 只更新本请求的计数；只有「到点了该发一帧」的那一次
//     才拿 stateMu 发布，且每请求每 1s 至多一次。绝不每 token 复制 attempts 或广播订阅者。
//  3. **不把心跳/帧字节当 token**：只数真实业务文本（含思考/工具参数）的长度，SSE 注释心跳、
//     [DONE]、竞速败者的输出都不计入。上游在流里自报了累计 usage 时按它覆盖，不再叠加估算。
const (
	// liveOutputSourceUnavailable 还没有可信输出（等待首字），与「已知 0」区分开。
	liveOutputSourceUnavailable = ""
	// liveOutputSourceEstimated 本地按已交付业务文本的字节数估算（说明语言/分词器会有偏差）。
	liveOutputSourceEstimated = "estimated"
	// liveOutputSourceUpstream 上游在流中自报的累计值（同一 attempt 覆盖而非相加）。
	liveOutputSourceUpstream = "upstream_partial"
)

// liveOutputBytesPerToken 是按字节估算 token 的口径（与 routing_trace.go 的
// routingTraceBytesPerToken 同一量级）。它只是显示用的粗估：中文/代码会偏差，
// 所以下发时必须带 source=estimated，不能冒充上游实报。
const liveOutputBytesPerToken = 4

// liveProgressPublishInterval 是进度合并窗口：同一请求在窗口内多次增量只发一帧。
// 测试可临时改写（它是普通 var，不参与并发安全边界——写入只发生在测试 init 阶段）。
var liveProgressPublishInterval = time.Second

// Per-request lock freezes source, bytes and first output as one observation.
// Never take stateMu while holding mu.
type requestLiveProgress struct {
	mu        sync.Mutex
	bytes     int64
	usage     int64
	hasUsage  bool
	first     time.Time
	published time.Time
	dirty     bool
	frozen    bool
}

type liveOutputSample struct {
	Tokens     int64
	Source     string
	FirstMs    int64
	FirstKnown bool
}

func (p *requestLiveProgress) sampleLocked(startedAt time.Time) liveOutputSample {
	var v liveOutputSample
	if p.hasUsage {
		v.Tokens, v.Source = p.usage, liveOutputSourceUpstream
	} else if p.bytes > 0 {
		v.Tokens, v.Source = 1+(p.bytes-1)/liveOutputBytesPerToken, liveOutputSourceEstimated
	}
	if !p.first.IsZero() {
		v.FirstMs, v.FirstKnown = max(int64(0), p.first.Sub(startedAt).Milliseconds()), true
	}
	return v
}

func (p *requestLiveProgress) sample(startedAt time.Time) liveOutputSample {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sampleLocked(startedAt)
}

func (p *requestLiveProgress) freeze(startedAt time.Time) liveOutputSample {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frozen, p.dirty = true, false
	return p.sampleLocked(startedAt)
}

func newRequestLiveProgress() *requestLiveProgress {
	return &requestLiveProgress{}
}

func (p *requestLiveProgress) resetTokens() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bytes, p.usage, p.hasUsage, p.dirty = 0, 0, false, false
	p.published = time.Time{}
}

// Count only semantic UTF-8 bytes, never formatting separators, roles or
// protocol framing. Rounding happens once on the aggregate, not per chunk.
func liveMessageBytes(msg *transformerModel.Message) int64 {
	if msg == nil {
		return 0
	}
	n := len(msg.GetReasoningContent())
	if msg.Content.Content != nil {
		n += len(*msg.Content.Content)
	}
	for _, part := range msg.Content.MultipleContent {
		if part.Text != nil {
			n += len(*part.Text)
		}
	}
	for _, call := range msg.ToolCalls {
		n += len(call.Function.Name) + len(call.Function.Arguments)
	}
	return int64(n)
}

func (s *RequestState) observeDeliveredStreamChunk(resp *transformerModel.InternalLLMResponse) {
	if s == nil || s.progress == nil || resp == nil || resp.Object == "[DONE]" {
		return
	}
	var n int64
	for _, choice := range resp.Choices {
		n += liveMessageBytes(choice.Message) + liveMessageBytes(choice.Delta)
	}
	usage := resp.Usage
	hasUsage := usage != nil && (usage.CompletionTokens > 0 || (usage.CompletionTokens == 0 && usage.CompletionTokensReported))
	if n == 0 && !hasUsage {
		return
	}
	p := s.progress
	p.mu.Lock()
	if p.frozen {
		p.mu.Unlock()
		return
	}
	now := nowForLiveState()
	first := n > 0 && p.first.IsZero()
	if first {
		p.first = now
	}
	changed := first || (hasUsage && (!p.hasUsage || p.usage != usage.CompletionTokens)) || (n > 0 && !p.hasUsage)
	p.bytes += n
	if hasUsage {
		p.usage, p.hasUsage = usage.CompletionTokens, true
	}
	if !changed {
		p.mu.Unlock()
		return
	}
	delay := liveProgressPublishInterval - now.Sub(p.published)
	immediate := p.published.IsZero() || delay <= 0
	register := !p.dirty
	p.dirty = !immediate
	if immediate {
		p.published = now
	}
	p.mu.Unlock()
	if !immediate && !register {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	if s.Status != "running" || stateRequests[s.ID] != s {
		return
	}
	if immediate {
		// A concurrent chunk may have marked a new tail before stateMu was
		// acquired. This snapshot consumes it; later chunks must be able to
		// register again after the pending timer entry is removed.
		p.mu.Lock()
		p.dirty = false
		p.mu.Unlock()
		delete(liveTailDue, s)
		publishStateLocked(s)
	} else {
		queueLiveTailLocked(s, delay)
	}
}

// noteRescueRoundStarted 只在真正进入一轮救援**派发**时调用（还在等待或没有可派发候选时不记）。
// 它是「救援轮数」的唯一来源：用 state.Round（每次 startRound 的发送轮）会把它算成尝试数，
// 用 interventionRounds 又会把等待未发的那一轮算进去。
func (s *RequestState) noteRescueRoundStarted() {
	if s == nil {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	if s.Status != "running" {
		return
	}
	s.RescueRounds++
	publishStateLocked(s)
}
