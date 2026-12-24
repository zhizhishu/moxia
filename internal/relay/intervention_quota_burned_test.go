package relay

// A03：本请求内「额度永久耗尽」的 Key 按渠道熔断档位处理（含自动救援与人工分支）。
//
// gentle / standard：记下后本请求不再选它，换别的 Key / 别的渠道照常。
// direct（熔断全关）：不做本地拉黑，后续扫描与救援轮仍会派发它（用户拍板）。
// 只认上游明确的永久耗尽判定（insufficient_quota / RESOURCE_EXHAUSTED 且没有重试窗口）；
// 普通 429 不是永久，照旧按原节奏重试。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const (
	a03KeyOneAuth             = "Bearer a03-key-one"
	a03PermanentQuotaBody     = `{"error":{"code":"insufficient_quota","message":"Insufficient account quota"}}`
	a03TransientRateLimitBody = `{"error":{"code":429,"message":"Too many requests"}}`
)

// a03Upstream 按 Authorization 头区分两把 Key：key-one 的回答由 oneStatus/oneBody 决定，
// key-two 恒 500（继续可救，从而驱动救援轮次反复重扫候选）。
type a03Upstream struct {
	srv    *httptest.Server
	oneHit atomic.Int32
	twoHit atomic.Int32
}

func newA03Upstream(t *testing.T, oneStatus int, oneBody string) *a03Upstream {
	t.Helper()
	up := &a03Upstream{}
	up.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") == a03KeyOneAuth {
			up.oneHit.Add(1)
			w.WriteHeader(oneStatus)
			_, _ = w.Write([]byte(oneBody))
			return
		}
		up.twoHit.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"a03 sibling key unavailable","type":"server_error"}}`))
	}))
	t.Cleanup(up.srv.Close)
	return up
}

// a03Channel 建一个 direct 档（绕过 Key 冷却）的双 Key 渠道：key-one 是上游判死的那把。
func a03Channel(t *testing.T, upstreamURL string) dbmodel.Channel {
	t.Helper()
	return a03ChannelMode(t, upstreamURL, dbmodel.CircuitModeDirect)
}

// a03ChannelMode 同上，但显式指定熔断档位。
func a03ChannelMode(t *testing.T, upstreamURL, mode string) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:                  "a03-burned-key-channel",
		Type:                  outbound.OutboundTypeOpenAIChat,
		Enabled:               true,
		CircuitMode:           mode,
		DisableCircuitBreaker: mode == dbmodel.CircuitModeDirect,
		Model:                 "upstream-model",
		ModelMapping:          map[string]string{"request-model": "upstream-model"},
		Priority:              1,
		BaseUrls:              []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys: []dbmodel.ChannelKey{
			{Enabled: true, ChannelKey: "a03-key-one"},
			{Enabled: true, ChannelKey: "a03-key-two"},
		},
	}
	if err := op.ChannelCreate(&channel, context.Background()); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	return channel
}

// a03Failed：流式救援可能已提交 200 + 心跳，失败落在流内统一错误事件里。
func a03Failed(rec *httptest.ResponseRecorder) bool {
	return rec.Code >= 400 || strings.Contains(rec.Body.String(), "service_unavailable")
}

// TestExhaustedKeyFollowsCircuitTier 钉主路径：gentle / standard 下 key-one 判永久耗尽后，
// 本请求后续轮次不再选它、key-two 继续被用；direct 不拉黑，key-one 在后续救援轮仍被派发。
func TestExhaustedKeyFollowsCircuitTier(t *testing.T) {
	for _, mode := range []string{dbmodel.CircuitModeDirect, dbmodel.CircuitModeGentle, dbmodel.CircuitModeStandard} {
		t.Run(mode, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			enableAutomaticRescue(t)
			withZeroRescueJitter(t)
			withAutoRescueCap(t, 2*time.Second)

			upstream := newA03Upstream(t, http.StatusTooManyRequests, a03PermanentQuotaBody)
			a03ChannelMode(t, upstream.srv.URL, mode)

			rec, c := newChatGin()
			Handler(inbound.InboundTypeOpenAIChat, c)
			if !a03Failed(rec) {
				t.Fatalf("every candidate key failed; the caller must see a failure, got %d body=%s", rec.Code, rec.Body.String())
			}
			one, two := upstream.oneHit.Load(), upstream.twoHit.Load()
			if mode == dbmodel.CircuitModeDirect {
				if one < 2 {
					t.Fatalf("direct tier must not blacklist the exhausted key: key-one dispatched %d times, want >=2", one)
				}
				if two < 2 {
					t.Fatalf("the sibling key must keep being retried, got %d dispatches", two)
				}
			} else {
				if one != 1 {
					t.Fatalf("%s: permanently exhausted key was dispatched %d times in one request, want 1", mode, one)
				}
				if two < 1 {
					t.Fatalf("%s: the sibling key must still be used, got %d dispatches", mode, two)
				}
			}
			if got := len(intervention.List()); got != 0 {
				t.Fatalf("pending must be cleaned up, got %d", got)
			}
		})
	}
}

// TestTransientRateLimitDoesNotBurnKey 是反向钉：普通 429（没有「额度永久耗尽」语义）
// 不算永久耗尽，key-one 在后续轮次里仍会被再次选中。
func TestTransientRateLimitDoesNotBurnKey(t *testing.T) {
	setupRescueDeadlineDB(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 1500*time.Millisecond)

	upstream := newA03Upstream(t, http.StatusTooManyRequests, a03TransientRateLimitBody)
	a03Channel(t, upstream.srv.URL)

	_, c := newChatGin()
	Handler(inbound.InboundTypeOpenAIChat, c)
	if got := upstream.oneHit.Load(); got < 2 {
		t.Fatalf("a plain 429 must not be treated as permanent exhaustion: key-one dispatched %d times", got)
	}
}

// TestManualRescueOnExhaustedKeyStopsWithoutDispatch 钉人工分支：操作员正好选中本请求
// 已判耗尽的 Key 时，不静默改打别的 Key、也不偷偷重打它，而是按统一错误收尾。
func TestManualRescueOnExhaustedKeyStopsWithoutDispatch(t *testing.T) {
	ctx, user, key, _, _ := tierRelayFixture(t)
	balancer.ResetRuntimeTelemetry()
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatalf("clear fixture relay logs: %v", err)
	}
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 3*time.Second)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "30"); err != nil {
		t.Fatalf("set budget: %v", err)
	}

	upstream := newA03Upstream(t, http.StatusTooManyRequests, a03PermanentQuotaBody)
	// gentle 档才在本请求内记下耗尽的 Key（direct 不拉黑，见 TestExhaustedKeyFollowsCircuitTier）。
	channel := a03ChannelMode(t, upstream.srv.URL, dbmodel.CircuitModeGentle)
	seedB2PlanRoute(t, ctx, "request-model", "upstream-model", channel)

	router := tierChatRouter()
	const body = `{"model":"request-model","stream":true,"messages":[{"role":"user","content":"ping"}]}`
	resCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		resCh <- doRequestLimitEndpoint(t, router, http.MethodPost, tierChatPath, key.APIKey, "", body)
	}()

	snap := waitForPlanPending(t, 5*time.Second)
	if snap == nil || snap.UserID != user.ID || snap.APIKeyID != key.ID {
		t.Fatal("no pending intervention for the authenticated user and API key")
	}
	if got := upstream.oneHit.Load(); got != 1 {
		t.Fatalf("exhausted key must have been dispatched exactly once before the manual rescue, got %d", got)
	}

	otherHits := upstream.twoHit.Load()
	if err := intervention.Resolve(snap.ID, intervention.Resolution{
		Action:    intervention.ActionRetryChannel,
		ChannelID: channel.ID,
		KeyID:     channel.Keys[0].ID,
	}); err != nil {
		t.Fatalf("resolve manual rescue: %v", err)
	}

	var rec *httptest.ResponseRecorder
	select {
	case rec = <-resCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("relay did not stop after the manual rescue targeted an exhausted key")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("manual rescue on an exhausted key must end with the unified 503, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := upstream.oneHit.Load(); got != 1 {
		t.Fatalf("manual rescue re-dispatched the exhausted key (%d dispatches)", got)
	}
	if got := upstream.twoHit.Load(); got != otherHits {
		t.Fatalf("manual rescue switched to the sibling key: dispatches before=%d after=%d", otherHits, got)
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected exactly one relay log row, got %d", len(logs))
	}
	if !strings.Contains(logs[0].ErrorStrategy, "manual_rescue_key_quota_exhausted") {
		t.Fatalf("admin log must record why the manual rescue stopped, got %q", logs[0].ErrorStrategy)
	}
	if !strings.Contains(logs[0].ErrorCode, "moxia_key_quota_exhausted") {
		t.Fatalf("admin log error code = %q, want moxia_key_quota_exhausted", logs[0].ErrorCode)
	}
}
