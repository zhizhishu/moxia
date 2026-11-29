package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// fix/race-dispatch-timing：渠道等待时间只算「真的在等上游」。
//
// 记账起点现在只有一处：底层发包出口 relayAttempt.dispatchUpstream
// （sendRequestObserved -> sendRequest -> 这里），普通链 forward() 和竞速 contender
// 共用它。下面三个测试把口径钉死：
//   1) 打点落在真发包那一刻：本地准备（鉴权 / 适配器转换 / body 构建 / 审计 / 建客户端）
//      无论多慢都不进渠道等待时间；
//   2) 竞速赢家那条 attempt 的 Duration ≈ 假上游的实际耗时，且明显小于「准备+上游」；
//   3) 全败竞速里每个真失败 contender 的 Duration 同样只含上游耗时。
//
// 三个测试都在发包之前塞一段真实占位时间（prepDelay）来模拟本地准备，这样「准备+上游」
// 和「上游」在数值上分得开；容差取 prepDelay/2，任何一段准备漏进账面都会直接超限。

// TestDispatchMarkSitsAtSendNotLocalPreparation 钉住打点位置本身：普通链与竞速共用的那个
// 发包出口在真发请求时打点，且打点时刻晚于本地准备、早于上游收到请求。
func TestDispatchMarkSitsAtSendNotLocalPreparation(t *testing.T) {
	const (
		prepDelay     = 300 * time.Millisecond
		upstreamDelay = 80 * time.Millisecond
	)
	arrivedAt := make(chan time.Time, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		arrivedAt <- time.Now()
		time.Sleep(upstreamDelay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"dispatch-mark"}`)
	}))
	defer upstream.Close()

	outboundRequest, err := http.NewRequest(http.MethodPost, upstream.URL, strings.NewReader(`{"model":"dispatch-mark"}`))
	if err != nil {
		t.Fatalf("build outbound request: %v", err)
	}
	outboundRequest.Header.Set("Content-Type", "application/json")

	metrics := NewRelayMetrics(0, 0, "127.0.0.1", "dispatch-mark", nil)
	channel := &dbmodel.Channel{
		Name:     "dispatch-mark",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
	}
	attempt := &relayAttempt{
		relayRequest: &relayRequest{metrics: metrics},
		channel:      channel,
	}

	// 本地准备：这一段必须在渠道等待时间之外。
	time.Sleep(prepDelay)
	prepDone := time.Now()

	response, err := attempt.sendRequestObserved(outboundRequest)
	if err != nil {
		t.Fatalf("send request: %v", err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()

	dispatchedAt := metrics.attemptDispatchAt
	if dispatchedAt.IsZero() {
		t.Fatal("sendRequestObserved 没有记下发包时刻：渠道等待时间没有记账起点")
	}
	if metrics.RequestSentTime.IsZero() || !metrics.RequestSentTime.Equal(dispatchedAt) {
		t.Fatalf("RequestSentTime=%v 与发包时刻 %v 不是同一刻", metrics.RequestSentTime, dispatchedAt)
	}
	if dispatchedAt.Before(prepDone) {
		t.Fatalf("发包时刻 %v 早于本地准备结束 %v：本地准备被算进了渠道等待", dispatchedAt, prepDone)
	}
	var receivedAt time.Time
	select {
	case receivedAt = <-arrivedAt:
	case <-time.After(5 * time.Second):
		t.Fatal("假上游没有收到请求")
	}
	if dispatchedAt.After(receivedAt) {
		t.Fatalf("发包时刻 %v 晚于假上游收到请求的时刻 %v", dispatchedAt, receivedAt)
	}

	wait := time.Since(dispatchedAt)
	if wait < upstreamDelay {
		t.Fatalf("渠道等待 %v 小于假上游的实际耗时 %v：账面少了上游时间", wait, upstreamDelay)
	}
	if limit := upstreamDelay + prepDelay/2; wait > limit {
		t.Fatalf("渠道等待 %v 超出上游耗时 %v + 容差 %v：本地准备漏进了渠道等待", wait, upstreamDelay, prepDelay/2)
	}
}

// TestRaceWinnerWaitTimeMeasuresUpstreamOnly 是竞速赢家的口径：赢家那条 attempt 的
// Duration（也就是渠道 wait_time 的来源）必须≈上游耗时，而不是 runner 的准备+上游。
func TestRaceWinnerWaitTimeMeasuresUpstreamOnly(t *testing.T) {
	const (
		prepDelay     = 400 * time.Millisecond
		upstreamDelay = 100 * time.Millisecond
		winnerKey     = "race-winner-key"
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Header.Get("Authorization") != "Bearer "+winnerKey {
			// 输家：一直接到竞速把它取消为止，绝不可能先赢。
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		time.Sleep(upstreamDelay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"race-wait","choices":[{"message":{"role":"assistant","content":"upstream only"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()

	_, request, channel := setupRaceTestRequest(t, upstream.URL)
	channel.RaceKeyConcurrency = 2
	// 父请求上一次尝试留下的发包时刻（例如竞速前面跑过一路普通尝试）：竞速必须在发包前
	// 清掉它。racer 的 metrics 是 parent.metrics 的副本，不清就会继承这个陈旧起点，
	// 赢家等待直接变成半小时——下面「等待 ≤ 上游耗时+容差」会立刻失败。
	request.metrics.markAttemptDispatch(time.Now().Add(-30 * time.Minute))
	// 本次请求的本地准备（鉴权 / body 构建 / 审计）。
	time.Sleep(prepDelay)

	contenders := []raceContender{
		{
			channel:         channel,
			key:             dbmodel.ChannelKey{ID: 1, ChannelID: channel.ID, Enabled: true, ChannelKey: winnerKey},
			internalRequest: request.internalRequest,
			runtimeModel:    "gpt-4o",
		},
		{
			channel:         channel,
			key:             dbmodel.ChannelKey{ID: 2, ChannelID: channel.ID, Enabled: true, ChannelKey: "race-slow-key"},
			internalRequest: request.internalRequest,
			runtimeModel:    "gpt-4o",
		},
	}

	result, winner := runRaceContenders(request, contenders, "chat", 30)
	if !result.Success || winner == nil {
		t.Fatalf("竞速必须由一个 contender 赢下: result=%#v winner=%#v", result, winner)
	}
	if winner.key.ID != 1 {
		t.Fatalf("赢家是 key %d，期望 1", winner.key.ID)
	}

	attempts := request.iter.Attempts()
	var winnerAttempt *dbmodel.ChannelAttempt
	for i := range attempts {
		if attempts[i].ChannelKeyID == 1 && attempts[i].Status == dbmodel.AttemptSuccess && attempts[i].Msg != dbmodel.AttemptMsgRacedOut {
			winnerAttempt = &attempts[i]
		}
	}
	if winnerAttempt == nil {
		t.Fatalf("赢家那条 attempt 没有落账: %+v", attempts)
	}

	total := time.Since(request.metrics.StartTime)
	if total < prepDelay+upstreamDelay {
		t.Fatalf("请求跨度 %v 小于本测试注入的准备 %v + 上游 %v：前提不成立", total, prepDelay, upstreamDelay)
	}
	wait := time.Duration(winnerAttempt.Duration) * time.Millisecond
	if wait < upstreamDelay {
		t.Fatalf("赢家渠道等待 %v 小于假上游的实际耗时 %v：账面少了上游时间", wait, upstreamDelay)
	}
	if limit := upstreamDelay + prepDelay/2; wait > limit {
		t.Fatalf("赢家渠道等待 %v 超出上游耗时 %v + 容差 %v：本地准备或陈旧起点漏进了渠道等待", wait, upstreamDelay, prepDelay/2)
	}
	if wait+prepDelay/2 > total {
		t.Fatalf("赢家渠道等待 %v 逼近整次请求跨度 %v：渠道等待没有排除本地准备", wait, total)
	}
}

// TestRaceAllFailedWaitTimeMeasuresUpstreamOnly 是全败一侧：没有任何 contender 赢时，
// 每个真失败 contender 的 Duration 同样只含自己的上游耗时。
func TestRaceAllFailedWaitTimeMeasuresUpstreamOnly(t *testing.T) {
	const (
		prepDelay     = 400 * time.Millisecond
		upstreamDelay = 100 * time.Millisecond
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(upstreamDelay)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"busy"}}`)
	}))
	defer upstream.Close()

	_, request, channel := setupRaceTestRequest(t, upstream.URL)
	request.metrics.markAttemptDispatch(time.Now().Add(-30 * time.Minute))
	time.Sleep(prepDelay)

	result, winner := runRaceContenders(request, []raceContender{
		{
			channel:         channel,
			key:             dbmodel.ChannelKey{ID: 1, ChannelID: channel.ID, Enabled: true, ChannelKey: "race-busy-one"},
			internalRequest: request.internalRequest,
			runtimeModel:    "gpt-4o",
		},
		{
			channel:         channel,
			key:             dbmodel.ChannelKey{ID: 2, ChannelID: channel.ID, Enabled: true, ChannelKey: "race-busy-two"},
			internalRequest: request.internalRequest,
			runtimeModel:    "gpt-4o",
		},
	}, "chat", 30)
	if result.Success || winner != nil {
		t.Fatalf("两路都是 429 的竞速不该成功: result=%#v winner=%#v", result, winner)
	}

	tested := 0
	for _, attempt := range request.iter.Attempts() {
		if attempt.Status != dbmodel.AttemptFailed || attempt.Msg == dbmodel.AttemptMsgRacedOut {
			continue
		}
		tested++
		wait := time.Duration(attempt.Duration) * time.Millisecond
		if wait < upstreamDelay {
			t.Fatalf("全败 contender 的渠道等待 %v 小于假上游的实际耗时 %v：账面少了上游时间", wait, upstreamDelay)
		}
		if limit := upstreamDelay + prepDelay/2; wait > limit {
			t.Fatalf("全败 contender 的渠道等待 %v 超出上游耗时 %v + 容差 %v：本地准备或陈旧起点漏进了渠道等待", wait, upstreamDelay, prepDelay/2)
		}
	}
	if tested != 2 {
		t.Fatalf("全败竞速记了 %d 条真失败 attempt，期望 2: %+v", tested, request.iter.Attempts())
	}
}
