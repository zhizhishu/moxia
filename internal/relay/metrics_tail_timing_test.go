package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 收尾尾巴不算进上游耗时（Track 1，2026-12）。
//
// 一次尝试只有一个上游结束点：attempt() 在 forward() 返回处捕获它（markUpstreamEnd）。
//   - attempt.Duration = attemptEndAt − attemptDispatchAt（endAttemptSpan 里算，不在调用时取墙钟）；
//   - use_time          = 同一个 attemptEndAt − StartTime（elapsed → Save → relay_logs.use_time）。
//
// 尾巴被放大成一条可观测的边界：slowCollectInbound 在 collectResponse 的第一步
// （GetInternalResponse 调用时）先记录当时的边界状态，再睡 collectDelay。截断流按 R2
// 不发布会话 owner，但 collectResponse 的尾巴仍在这段窗口里真实执行。
//
// 断言全部是「同一批观测彼此相等 / 有因果先后」，没有绝对墙钟截止时间：CI 调度慢也只会
// 让整次 attempt 更长，不会把尾巴误报成上游耗时（或反过来）。

// collectBoundary 是「collectResponse 开始那一刻」的快照。
type collectBoundary struct {
	at          time.Time
	attempts    []dbmodel.ChannelAttempt
	endTimeSet  bool
	endEqualsAt bool
}

// slowCollectInbound 只拖慢 GetInternalResponse（collectResponse 的第一步），
// forward() 用到的其它方法原样直通。
type slowCollectInbound struct {
	transformerModel.Inbound
	delay   time.Duration
	metrics *RelayMetrics
	iter    *balancer.Iterator
	seen    *collectBoundary
}

func (s slowCollectInbound) GetInternalResponse(ctx context.Context) (*transformerModel.InternalLLMResponse, error) {
	if s.seen != nil && s.seen.at.IsZero() {
		s.seen.at = time.Now()
		if s.metrics != nil {
			s.seen.endTimeSet = !s.metrics.EndTime.IsZero()
			s.seen.endEqualsAt = s.metrics.EndTime.Equal(s.metrics.attemptEndAt)
		}
		if s.iter != nil {
			s.seen.attempts = append([]dbmodel.ChannelAttempt(nil), s.iter.Attempts()...)
		}
	}
	time.Sleep(s.delay)
	return s.Inbound.GetInternalResponse(ctx)
}

// TestAttemptUsesOneCapturedUpstreamEnd 是主用例：审计 span 与 use_time 都收口在同一个
// 上游结束时刻，collectResponse 的慢尾巴两头都进不去。
func TestAttemptUsesOneCapturedUpstreamEnd(t *testing.T) {
	const (
		upstreamDelay = 50 * time.Millisecond
		collectDelay  = 400 * time.Millisecond
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(upstreamDelay)
		// 流式中断：终态成功，但输出不完整标记必须跟着这一次尝试落审计。
		writeTruncatedChatBody(w, r)
	}))
	defer upstream.Close()

	_, request, channel := setupRaceTestRequest(t, upstream.URL)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	channel.Keys = []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "tail-key"}}
	if err := op.ChannelCreate(channel, context.Background()); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	reloadedChannel, err := op.ChannelGet(channel.ID, context.Background())
	if err != nil || reloadedChannel == nil || len(reloadedChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloadedChannel)
	}
	channel = reloadedChannel
	if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatalf("enable relay log keep: %v", err)
	}
	if err := op.RelayLogClear(context.Background(), nil); err != nil {
		t.Fatalf("clear relay logs: %v", err)
	}
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	stream := true
	request.internalRequest.Stream = &stream
	boundary := &collectBoundary{}
	request.inAdapter = slowCollectInbound{
		Inbound: request.inAdapter,
		delay:   collectDelay,
		metrics: request.metrics,
		iter:    request.iter,
		seen:    boundary,
	}

	ra := &relayAttempt{
		relayRequest:         request,
		outAdapter:           outbound.Get(outbound.OutboundTypeOpenAIChat),
		channel:              channel,
		usedKey:              channel.Keys[0],
		firstTokenTimeOutSec: 30,
	}

	result := ra.attempt()
	total := time.Since(request.metrics.StartTime)

	if result.Success || !result.Written || result.Retryable {
		t.Fatalf("截断流必须是已交付的不可重试失败: %#v", result)
	}

	// 1) 尾巴开始时，收口已经完成：EndTime 已打点、审计行已落且带标记。
	if boundary.at.IsZero() {
		t.Fatal("collectResponse 没有被执行：这个用例证明不了尾巴被剥离")
	}
	if !boundary.endTimeSet {
		t.Fatal("collectResponse 开始时 EndTime 还没打点：计时终点跑到了尾巴之后")
	}
	if !boundary.endEqualsAt {
		t.Fatal("一次尝试只该有一个上游结束点：EndTime 与 attemptEndAt 不是同一刻")
	}
	if len(boundary.attempts) != 1 {
		t.Fatalf("collectResponse 开始时审计行应当已经落定: %#v", boundary.attempts)
	}
	if boundary.attempts[0].Status != dbmodel.AttemptFailed {
		t.Fatalf("审计状态 = %s, 期望 failed", boundary.attempts[0].Status)
	}
	if boundary.attempts[0].OutputIncompleteReason != dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal {
		t.Fatalf("输出不完整标记在收口顺序里丢了: %#v", boundary.attempts[0])
	}

	// 2) attempt.Duration 必须正好等于「结束时刻 − 发包时刻」，不是调用时的墙钟。
	metrics := request.metrics
	if metrics.attemptDispatchAt.IsZero() || metrics.attemptEndAt.IsZero() {
		t.Fatalf("这次尝试必须有发包/结束两个打点: dispatch=%v end=%v", metrics.attemptDispatchAt, metrics.attemptEndAt)
	}
	attempts := request.iter.Attempts()
	if len(attempts) != 1 {
		t.Fatalf("成功尝试应当只落一条审计: %#v", attempts)
	}
	wantDuration := metrics.attemptEndAt.Sub(metrics.attemptDispatchAt).Milliseconds()
	if int64(attempts[0].Duration) != wantDuration {
		t.Fatalf("attempt.Duration = %dms, 期望结束时刻-发包时刻 = %dms", attempts[0].Duration, wantDuration)
	}
	// 上游真的睡过 upstreamDelay：结束时刻不可能早于它。
	if wantDuration < int64(upstreamDelay/time.Millisecond) {
		t.Fatalf("attempt.Duration = %dms，比假上游的实际耗时 %v 还短：账面少了上游时间", wantDuration, upstreamDelay)
	}

	// 3) 截断流不得发布会话 owner（Wave 3 R2 不变量：截断/失败流不发布半截对话/会话
	// owner，但仍按已交付 usage 计费）。尾巴确实执行过由上面的 boundary.at（进入
	// collectResponse 时的边界快照）和整次 attempt 的 total 跨度证明，不再依赖会话写库。
	if session, ok, err := op.ResponseSessionOwner(context.Background(), metrics.InternalResponse.ID); err != nil || ok {
		t.Fatalf("截断流不得发布会话 owner（R2）: ok=%v err=%v session=%#v", ok, err, session)
	}

	// 4) 落库的 use_time 必须正好是「结束时刻 − StartTime」，不是 Save 那一刻的墙钟。
	request.metrics.Save(context.Background(), false, result.Err, attempts)
	logs, err := op.RelayLogList(context.Background(), nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("落库应当只有一行中继日志, got %d", len(logs))
	}
	wantUseTime := metrics.EndTime.Sub(metrics.StartTime).Milliseconds()
	if int64(logs[0].UseTime) != wantUseTime {
		t.Fatalf("use_time = %dms, 期望结束时刻-StartTime = %dms", logs[0].UseTime, wantUseTime)
	}
	// 5) 尾巴不进 use_time：落库值 + 注入的尾巴，短于整次 attempt() 的实际跨度。
	if int64(logs[0].UseTime)+int64(collectDelay/time.Millisecond) > total.Milliseconds() {
		t.Fatalf("use_time=%dms + 尾巴 %v 超过整次跨度 %v：尾巴被算进了上游耗时",
			logs[0].UseTime, collectDelay, total)
	}
	if int64(logs[0].UseTime) >= total.Milliseconds() {
		t.Fatalf("use_time=%dms 不小于整次跨度 %v：Save 又读了一次墙钟", logs[0].UseTime, total)
	}
}

// TestRelayMetricsMarkUpstreamEndIsOneEndForBothMarks 钉住唯一的上游结束点：
// 同一次打点既进 attemptEndAt（attempt.Duration）也进 EndTime（use_time）。
func TestRelayMetricsMarkUpstreamEndIsOneEndForBothMarks(t *testing.T) {
	m := NewRelayMetrics(0, 0, "127.0.0.1", "one-end-model", nil)
	start := time.Now()
	time.Sleep(40 * time.Millisecond)
	endedAt := time.Now()
	m.markUpstreamEnd(endedAt)

	if !m.attemptEndAt.Equal(endedAt) || !m.EndTime.Equal(endedAt) {
		t.Fatalf("两处打点必须是同一刻: attemptEnd=%v end=%v want=%v", m.attemptEndAt, m.EndTime, endedAt)
	}
	if got, want := m.elapsed(), endedAt.Sub(m.StartTime); got != want {
		t.Fatalf("elapsed = %v, 期望 %v（= EndTime − StartTime）", got, want)
	}
	if endedAt.Sub(start) < 30*time.Millisecond {
		t.Fatalf("前提不成立：注入的等待 %v 太短", endedAt.Sub(start))
	}

	// 尾巴：打点之后再怎么拖，use_time 都不动。
	time.Sleep(80 * time.Millisecond)
	if got := m.elapsed(); got != endedAt.Sub(m.StartTime) {
		t.Fatalf("打点之后 elapsed 不许再走墙钟: %v", got)
	}
}

// TestRelayMetricsAttemptEndIsPerAttempt 每次 attempt 入口都会清掉上一次的结束时刻，
// 所以本地准备就失败、没发包的尝试不会拿着上一次的结束时刻记账。
func TestRelayMetricsAttemptEndIsPerAttempt(t *testing.T) {
	m := NewRelayMetrics(0, 0, "127.0.0.1", "per-attempt-model", nil)
	m.markAttemptDispatch(time.Now())
	m.markUpstreamEnd(time.Now())
	m.resetAttemptDispatch()
	if !m.attemptDispatchAt.IsZero() || !m.attemptEndAt.IsZero() {
		t.Fatalf("新一次尝试必须从零开始: dispatch=%v end=%v", m.attemptDispatchAt, m.attemptEndAt)
	}
}

// TestRelayMetricsElapsedWithoutMarkUsesWallClock 是兼容面：图片 / 视频 / 异步等不走
// attempt() 的路径没有打点，必须保持旧的「Save 那一刻的墙钟」口径，不能变成 0。
func TestRelayMetricsElapsedWithoutMarkUsesWallClock(t *testing.T) {
	m := NewRelayMetrics(0, 0, "127.0.0.1", "no-mark-model", nil)
	time.Sleep(30 * time.Millisecond)
	before := m.elapsed()
	time.Sleep(30 * time.Millisecond)
	after := m.elapsed()
	if !m.EndTime.IsZero() || !m.attemptEndAt.IsZero() {
		t.Fatalf("没打点的请求不该凭空多出结束时刻: end=%v attemptEnd=%v", m.EndTime, m.attemptEndAt)
	}
	if before < 20*time.Millisecond {
		t.Fatalf("未打点的 elapsed = %v，不该被压成 0", before)
	}
	if after <= before {
		t.Fatalf("未打点的 elapsed 必须继续按墙钟走：%v -> %v", before, after)
	}
}

// TestEndAttemptSpanKeepsCacheSummaryAndOutputIncomplete 是收口顺序的契约：标记与摘要都
// 必须在 span.End 之前写入（span 的 setter 在 End 之后会被静默丢掉），而 Duration 用的是
// 捕获的结束时刻。
func TestEndAttemptSpanKeepsCacheSummaryAndOutputIncomplete(t *testing.T) {
	_, request, channel := setupRaceTestRequest(t, "http://upstream.example")
	metrics := request.metrics
	dispatchedAt := time.Now()
	metrics.markAttemptDispatch(dispatchedAt)
	metrics.markUpstreamEnd(dispatchedAt.Add(300 * time.Millisecond))
	metrics.stageOutboundCacheSummary(&dbmodel.OutboundCacheSummary{
		Status:    dbmodel.OutboundCacheSummaryStatusOK,
		Total:     1,
		BodyBytes: 32,
		Slots:     []dbmodel.OutboundCacheSlot{{Path: "messages[0].content[1]", CacheType: "ephemeral"}},
	})
	metrics.commitOutboundCacheSummary()

	ra := &relayAttempt{relayRequest: request, channel: channel, usedKey: dbmodel.ChannelKey{ID: 1}}
	ra.outputIncompleteReason = dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal
	span := request.iter.StartAttempt(channel.ID, 1, channel.Name)
	// 成功分支在 endAttemptSpan 之前的这两步：先落标记，再由 endAttemptSpan 落摘要 + End。
	span.SetOutputIncompleteReason(ra.outputIncompleteReason)
	ra.endAttemptSpan(span, dbmodel.AttemptSuccess, http.StatusOK, "")

	attempts := request.iter.Attempts()
	if len(attempts) != 1 {
		t.Fatalf("span.End 应当只追加一条尝试: %#v", attempts)
	}
	if attempts[0].OutputIncompleteReason != dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal {
		t.Fatalf("输出不完整标记丢了: %#v", attempts[0])
	}
	summary := attempts[0].CacheSummary
	if summary == nil || summary.Total != 1 || summary.BodyBytes != 32 {
		t.Fatalf("出站缓存摘要丢了: %#v", summary)
	}
	if attempts[0].Duration != 300 {
		t.Fatalf("Duration = %dms, 期望正好等于结束时刻-发包时刻 = 300ms", attempts[0].Duration)
	}
}
