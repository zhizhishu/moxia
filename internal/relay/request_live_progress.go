package relay

import (
	"strings"
	"sync/atomic"
	"time"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// 进行中请求的「输出 token / 首字」实时进度。
//
// 三条硬规矩（改这里之前先读一遍）：
//  1. **只读观测**：这些计数器永远不回写 RelayMetrics/Stats/quota/日志。计费仍以落库
//     usage 为准（metrics_log.go / metrics_persist.go），实时数字只是给管理员看
//     「这条请求是不是在动、动了多少」，绝不会因为估算而多扣一分钱。
//  2. **热路径不拿全局锁**：每个 chunk 只做几次原子加/CAS；只有「到点了该发一帧」的那一次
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

// requestLiveProgress 是单个请求的本地进度计数器。
//
// 用原子量而不是锁：一个 chunk 一条路径只加一次数，不会因为某个订阅者慢而卡住上游读取。
// RequestState 里只放它的**指针**（progress 字段），发布快照时读成定值，绝不复制原子量。
type requestLiveProgress struct {
	tokens        atomic.Int64 // 当前轮次已见输出 token（估算值或上游累计值）
	source        atomic.Int32 // 0=不可用 1=估算 2=上游累计
	firstOutputNs atomic.Int64 // 首个真实业务输出的墙钟时刻（纳秒，0=还没有）
	lastPublishNs atomic.Int64 // 上次发布进度的墙钟时刻（纳秒，0=还没发过）
	// frozen 表示这条请求已经到终态、计数已定格：终态帧、重连快照、迟到的 chunk
	// 必须看到同一份数——晚到的原子加不许再改动它（否则终态行会显示下一轮的数）。
	frozen atomic.Bool
}

// liveOutputSample 是一次**定值**采样：复制计数，不持原子量也不持指针。
// 快照/DTO 只带这个采样，序列化时不会读到还在变的半帧（C10）。
type liveOutputSample struct {
	Tokens  int64
	Source  string
	FirstMs int64
}

// sample 读取当前计数的一份定值；nil 计数器返回全零（Unknown 而不是 0）。
func (p *requestLiveProgress) sample(startedAt time.Time) liveOutputSample {
	if p == nil {
		return liveOutputSample{}
	}
	return liveOutputSample{
		Tokens:  p.tokens.Load(),
		Source:  p.sourceName(),
		FirstMs: p.firstOutputMs(startedAt),
	}
}

// freeze 定格计数并返回定格后的采样。
// 先置冻结标记再读：之后任何迟到增量都会被 observeLiveOutput 挡掉，于是终态帧、
// 之后的重连快照、以及任何晚到的进度帧拿到的都是同一份值。
func (p *requestLiveProgress) freeze(startedAt time.Time) liveOutputSample {
	if p == nil {
		return liveOutputSample{}
	}
	p.frozen.Store(true)
	return p.sample(startedAt)
}

func newRequestLiveProgress() *requestLiveProgress {
	return &requestLiveProgress{}
}

// resetTokens 在开始新一轮发送前清零本轮输出计数（首字时刻保留：它属于整个请求）。
func (p *requestLiveProgress) resetTokens() {
	if p == nil {
		return
	}
	p.tokens.Store(0)
	p.source.Store(0)
}

func (p *requestLiveProgress) sourceName() string {
	if p == nil {
		return liveOutputSourceUnavailable
	}
	switch p.source.Load() {
	case 1:
		return liveOutputSourceEstimated
	case 2:
		return liveOutputSourceUpstream
	default:
		return liveOutputSourceUnavailable
	}
}

// firstOutputMs 是「首个真实业务输出」相对请求开始时刻的毫秒数；心跳/开场帧不算首字。
func (p *requestLiveProgress) firstOutputMs(startedAt time.Time) int64 {
	if p == nil || startedAt.IsZero() {
		return 0
	}
	first := p.firstOutputNs.Load()
	if first == 0 {
		return 0
	}
	ms := (first - startedAt.UnixNano()) / int64(time.Millisecond)
	if ms < 0 {
		return 0
	}
	return ms
}

// observeDeliveredStreamChunk 从一条**已转换成入站格式**的上游增量里取业务输出量。
//
// 只数 content / reasoning / tool_calls 的文本长度（复用落库估算的同一取词口径），
// 不数 SSE 帧、注释心跳、[DONE]，也不数竞速败者（败者根本走不到这条已交付路径）。
func (s *RequestState) observeDeliveredStreamChunk(resp *transformerModel.InternalLLMResponse) {
	if s == nil || s.progress == nil || resp == nil || resp.Object == "[DONE]" {
		return
	}
	var upstreamCumulative int64
	if resp.Usage != nil {
		upstreamCumulative = resp.Usage.CompletionTokens
	}
	var text strings.Builder
	for _, choice := range resp.Choices {
		if choice.Message != nil {
			writeMessageTextForEstimate(&text, choice.Message, true)
		}
		if choice.Delta != nil {
			writeMessageTextForEstimate(&text, choice.Delta, true)
		}
	}
	var estimated int64
	if text.Len() > 0 {
		estimated = int64((text.Len() + liveOutputBytesPerToken - 1) / liveOutputBytesPerToken)
	}
	if estimated == 0 && upstreamCumulative == 0 {
		return
	}
	s.observeLiveOutput(estimated, upstreamCumulative)
}

// observeLiveOutput 记录一次真实到达下游的业务输出并按窗口节流发布。
func (s *RequestState) observeLiveOutput(estimatedTokens, upstreamCumulative int64) {
	progress := s.progress
	if progress == nil || progress.frozen.Load() {
		// 终态已定格：迟到的 chunk 不许再改计数（终态行的数字必须是结论，不是续播）。
		return
	}
	now := nowForLiveState()
	changed := false
	switch {
	case upstreamCumulative > 0:
		// 上游自报的是**本 attempt 的累计值**：覆盖，不叠加（3,3,7,7 应当显示 7 而不是 20）。
		progress.tokens.Store(upstreamCumulative)
		progress.source.Store(2)
		changed = true
	case estimatedTokens > 0 && progress.source.Load() != 2:
		progress.tokens.Add(estimatedTokens)
		progress.source.CompareAndSwap(0, 1)
		changed = true
	}
	if !changed {
		return
	}
	progress.firstOutputNs.CompareAndSwap(0, now.UnixNano())
	s.publishLiveProgressIfDue(now)
}

// publishLiveProgressIfDue 每请求每窗口至多发布一帧进度：CAS 抢占发布权的那一个才拿全局锁。
func (s *RequestState) publishLiveProgressIfDue(now time.Time) {
	progress := s.progress
	if progress == nil {
		return
	}
	last := progress.lastPublishNs.Load()
	if last != 0 && now.UnixNano()-last < int64(liveProgressPublishInterval) {
		return
	}
	if !progress.lastPublishNs.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	if s.Status != "running" || s.progress != progress {
		return
	}
	publishStateLocked(s)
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
