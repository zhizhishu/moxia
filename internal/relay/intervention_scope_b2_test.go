package relay

// 救援的「原方案身份」闸门（A01/A02）验收。
//
// A01：人工救援的候选只能来自「这一档此刻允许这个模型的渠道」，档外渠道/自填模型必须硬拒；
// A02：救援等待期间撤权是**终止条件**，不是把请求放宽到全站模型池。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const b2UpstreamModel = "b2-plan-upstream-model"

// seedB2PlanRoute 把 VIP 的这一条模型规则指向若干渠道，上游模型名与请求模型名不同，
// 这样「档内目标模型」与「请求模型」在断言里能区分开。
func seedB2PlanRoute(t *testing.T, ctx context.Context, requestModel, upstreamModel string, channels ...dbmodel.Channel) dbmodel.AccessPlan {
	t.Helper()
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list access plans: %v", err)
	}
	var vip dbmodel.AccessPlan
	for _, plan := range plans {
		if plan.Slug == "vip" {
			vip = plan
			break
		}
	}
	if vip.ID == 0 {
		t.Fatal("vip plan not found")
	}
	rule := dbmodel.AccessRouteRule{
		RouteProfileID: vip.RouteProfileID,
		RequestModel:   requestModel,
		FallbackMode:   dbmodel.AccessRouteFallbackReturnGroup,
	}
	if err := op.AccessRouteRuleCreate(&rule, ctx); err != nil {
		t.Fatalf("create route rule: %v", err)
	}
	for _, channel := range channels {
		if err := op.AccessRouteTargetCreate(&dbmodel.AccessRouteTarget{
			RouteRuleID:   rule.ID,
			ChannelID:     channel.ID,
			UpstreamModel: upstreamModel,
			Priority:      1,
			Weight:        1,
			Enabled:       true,
		}, ctx); err != nil {
			t.Fatalf("create route target for channel %d: %v", channel.ID, err)
		}
	}
	// 规则/目标刚建好，重读一次方案：返回的对象要带上新规则（调用方拿它当「请求起始的档」）。
	plans, err = op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("reload access plans: %v", err)
	}
	for _, plan := range plans {
		if plan.ID == vip.ID {
			return plan
		}
	}
	t.Fatalf("vip plan disappeared after seeding the route")
	return vip
}

// b2FakeChannel 建一个 enabled 的 chat 渠道，返回渠道值与调用计数。
func b2FakeChannel(t *testing.T, ctx context.Context, name string, status int) (dbmodel.Channel, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"id":"b2-result","object":"chat.completion","model":"` + b2UpstreamModel + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":{"message":"b2 fixture channel unavailable","type":"server_error"}}`))
	}))
	t.Cleanup(upstream.Close)
	channel := dbmodel.Channel{
		Name:         name,
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		Model:        b2UpstreamModel,
		ModelMapping: map[string]string{tierRequestModel: b2UpstreamModel},
		Priority:     1,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "b2-route-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return channel, &calls
}

// TestScopedReselectRefusesRevokedOriginPlan 钉 A02 的重选闸门：仍持有 → 档内候选且
// PlanMembersOnly 恒为真；撤权 → 403 + errRescuePlanRevoked + 空分组（绝不回落全站池）。
func TestScopedReselectRefusesRevokedOriginPlan(t *testing.T) {
	ctx, user, key, vip, svip := tierRelayFixture(t)
	member, _ := b2FakeChannel(t, ctx, "b2-scope-member", http.StatusOK)
	foreign, _ := b2FakeChannel(t, ctx, "b2-scope-foreign", http.StatusOK)
	vip = seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, member)
	// foreign 只是「全站里的另一个 enabled 渠道」：不是这一档的成员，也不是这条规则的 target。

	c := b2GinContext(t)
	origin := routeGroupResult{AccessPlan: &vip, AccessRouteUsed: true, PlanMembersOnly: true}
	scoped, status, _, err := selectRouteGroupScoped(c, key.ID, tierRequestModel, origin)
	if err != nil || status != 0 {
		t.Fatalf("held plan must reselect in-plan, got status=%d err=%v", status, err)
	}
	if !scoped.PlanMembersOnly || scoped.AccessPlan == nil || scoped.AccessPlan.ID != vip.ID {
		t.Fatalf("scoped reselect must keep the origin identity: %+v", scoped)
	}
	if len(scoped.Group.Items) != 1 || scoped.Group.Items[0].ChannelID != member.ID {
		t.Fatalf("scoped reselect must only expose plan members, got %+v", scoped.Group.Items)
	}

	// 撤权：把主人从 VIP 降到 SVIP（Key 的显式绑定还在 VIP，但主人已不再被授予它）。
	if err := op.UserAccessPlanSet(user.ID, []int{svip.ID}, svip.ID, ctx); err != nil {
		t.Fatalf("revoke origin plan: %v", err)
	}
	revoked, status, msg, err := selectRouteGroupScoped(c, key.ID, tierRequestModel, origin)
	if !errors.Is(err, errRescuePlanRevoked) || status != http.StatusForbidden {
		t.Fatalf("revoked plan must stop the reselect, got status=%d msg=%q err=%v", status, msg, err)
	}
	if len(revoked.Group.Items) != 0 {
		t.Fatalf("revoked reselect must return no candidates, got %+v", revoked.Group.Items)
	}
	// 全站里确实有一条 enabled 的档外渠道可用：闸门仍然一个候选都不给它。
	storedForeign, foreignErr := op.ChannelGet(foreign.ID, ctx)
	if foreignErr != nil || storedForeign == nil || !storedForeign.Enabled {
		t.Fatalf("fixture needs an enabled out-of-plan channel: %+v err=%v", storedForeign, foreignErr)
	}
}

// TestVerifyManualRescueRejectsChannelOutsidePlan 钉 A01 的发送前闸门：档外渠道/自填模型
// 一律拒绝，档内渠道的模型名固定成档内目标（不接受前端自由填写）。
func TestVerifyManualRescueRejectsChannelOutsidePlan(t *testing.T) {
	ctx, user, key, vip, svip := tierRelayFixture(t)
	member, _ := b2FakeChannel(t, ctx, "b2-manual-member", http.StatusOK)
	foreign, foreignCalls := b2FakeChannel(t, ctx, "b2-manual-foreign", http.StatusOK)
	vip = seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, member)

	h := &relayHandlerPhases{
		c:            b2GinContext(t),
		apiKeyID:     key.ID,
		requestModel: tierRequestModel,
		originRoute:  routeGroupResult{AccessPlan: &vip, AccessRouteUsed: true, PlanMembersOnly: true},
	}
	h.manualOrigin = op.InterventionOrigin{APIKeyID: key.ID, UserID: user.ID, PlanID: vip.ID,
		RuleID: b2ManualRuleID(t, ctx, &vip), HadMembers: len(vip.MemberChannelIDs) != 0,
		RequestModel: tierRequestModel, RouteModel: tierRequestModel, Explicit: true, UsedRule: true,
		Pairs: []op.InterventionPair{{ChannelID: member.ID, ModelName: b2UpstreamModel}},
	}
	memberKeyID := member.Keys[0].ID
	foreignKeyID := foreign.Keys[0].ID

	got, err := h.verifyManualRescue(intervention.Resolution{Action: intervention.ActionRetryChannel, ChannelID: member.ID, KeyID: memberKeyID})
	if err != nil {
		t.Fatalf("in-plan channel must be accepted: %v", err)
	}
	if got.ModelName != b2UpstreamModel || !got.ModelFromPlan {
		t.Fatalf("in-plan model must be pinned to the plan target (no free-form escape), got %+v", got)
	}

	if _, err := h.verifyManualRescue(intervention.Resolution{Action: intervention.ActionRetryChannel, ChannelID: foreign.ID, KeyID: foreignKeyID}); !errors.Is(err, errRescueOutsidePlan) {
		t.Fatalf("out-of-plan channel must be rejected, got err=%v", err)
	}
	if got := foreignCalls.Load(); got != 0 {
		t.Fatalf("a rejected out-of-plan rescue must dispatch nothing, got %d upstream calls", got)
	}
	if _, err := h.verifyManualRescue(intervention.Resolution{
		Action: intervention.ActionRetryChannel, ChannelID: member.ID, KeyID: memberKeyID, ModelName: "b2-foreign-model",
	}); !errors.Is(err, errRescueOutsidePlan) {
		t.Fatalf("free-form model must be rejected inside a plan-scoped rescue, got err=%v", err)
	}

	// 撤权（主人降档）之后连档内渠道也不再放行。
	if err := op.UserAccessPlanSet(user.ID, []int{svip.ID}, svip.ID, ctx); err != nil {
		t.Fatalf("revoke origin plan: %v", err)
	}
	if _, err := h.verifyManualRescue(intervention.Resolution{Action: intervention.ActionRetryChannel, ChannelID: member.ID, KeyID: memberKeyID}); !errors.Is(err, errRescuePlanRevoked) {
		t.Fatalf("revoked plan must reject the manual rescue, got err=%v", err)
	}
}

// TestRescueStopsWhenOriginPlanRevokedDuringWait 是 A02 的端到端验收：
// 请求起始即显式持有 VIP（Pending 带上原方案身份），救援等待期间把 Key 改绑到 SVIP，
// 下一轮重选必须终止并用统一错误收尾，档外渠道一次都不许被调用。
func TestRescueStopsWhenOriginPlanRevokedDuringWait(t *testing.T) {
	ctx, user, key, vip, svip := tierRelayFixture(t)
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatalf("clear fixture relay logs: %v", err)
	}
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 3*time.Second)
	// 关掉救援首拍心跳：没有提前提交 200，最终失败才能如实回 503（否则只能写流内错误）。
	if err := op.SettingSetString(dbmodel.SettingKeyRelayStreamKeepaliveSec, "0"); err != nil {
		t.Fatalf("disable keepalive: %v", err)
	}

	var memberCalls atomic.Int32
	firstMemberCall := make(chan struct{})
	var once sync.Once
	memberUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		memberCalls.Add(1)
		once.Do(func() { close(firstMemberCall) })
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"b2 member unavailable","type":"server_error"}}`))
	}))
	t.Cleanup(memberUpstream.Close)
	// direct 档：失败后不进入 Key 冷却，重选巡次只由调度器的名义退避控制，
	// 这样「撤权发生在下一次重选之前」是确定的，不靠冷却时长赌博。
	member := dbmodel.Channel{
		Name:                  "b2-rescue-member",
		Type:                  outbound.OutboundTypeOpenAIChat,
		Enabled:               true,
		DisableCircuitBreaker: true,
		Model:                 b2UpstreamModel,
		ModelMapping:          map[string]string{tierRequestModel: b2UpstreamModel},
		Priority:              1,
		BaseUrls:              []dbmodel.BaseUrl{{URL: memberUpstream.URL}},
		Keys:                  []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "b2-member-key"}},
	}
	if err := op.ChannelCreate(&member, ctx); err != nil {
		t.Fatalf("create member channel: %v", err)
	}
	_, foreignCalls := b2FakeChannel(t, ctx, "b2-rescue-foreign", http.StatusOK)
	vip = seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, member)

	router := tierChatRouter()
	resCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, tierChatPath, strings.NewReader(tierChatBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		resCh <- rec
	}()

	select {
	case <-firstMemberCall:
	case <-time.After(5 * time.Second):
		t.Fatalf("member channel was never called")
	}

	// 救援已登记：Pending 必须带着原方案身份与「允许的候选」（A01）。
	snapshot := waitForPlanPending(t, 5*time.Second)
	if snapshot == nil {
		t.Fatalf("no pending intervention was registered")
	}
	if !snapshot.PlanMembersOnly || snapshot.OriginPlanID != vip.ID ||
		snapshot.APIKeyID != key.ID || snapshot.UserID != user.ID {
		t.Fatalf("pending must carry the origin plan identity: %+v", snapshot)
	}
	if len(snapshot.AllowedChannels) != 1 || snapshot.AllowedChannels[0].ChannelID != member.ID ||
		snapshot.AllowedChannels[0].ModelName != b2UpstreamModel {
		t.Fatalf("pending allowed channels must be the in-plan candidates: %+v", snapshot.AllowedChannels)
	}

	// 撤权：把主人从 VIP 降到 SVIP。下一轮重选必须终止而不是降级到全站。
	if err := op.UserAccessPlanSet(user.ID, []int{svip.ID}, svip.ID, ctx); err != nil {
		t.Fatalf("revoke origin plan: %v", err)
	}

	var rec *httptest.ResponseRecorder
	select {
	case rec = <-resCh:
	case <-time.After(8 * time.Second):
		t.Fatalf("relay did not stop after the origin plan was revoked")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("revoked rescue must end with the unified 503, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := foreignCalls.Load(); got != 0 {
		t.Fatalf("revocation must never fall back to the global pool: %d foreign upstream calls", got)
	}
	if got := len(intervention.List()); got != 0 {
		t.Fatalf("pending must be cleaned up after the revoked rescue, got %d", got)
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected exactly one relay log row, got %d", len(logs))
	}
	if !strings.Contains(logs[0].ErrorStrategy, "rescue_revoked") {
		t.Fatalf("admin log must record the revocation reason, got %q", logs[0].ErrorStrategy)
	}
}

// waitForPlanPending 等救援登记：返回带原方案身份的那一条快照（没有则 nil）。
func waitForPlanPending(t *testing.T, timeout time.Duration) *intervention.Snapshot {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, snap := range intervention.List() {
			if snap.Endpoint == "chat" {
				copied := snap
				return &copied
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

// b2GinContext 是选路/救援闸门用的最小 gin 上下文（只要 c.Request 与 Writer）。
func b2GinContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+tierRequestModel+`"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	return c
}

// Mutate only a synthetic choice between decision and dispatch: no endpoint is contacted.
func TestManualRescueRechecksInferredRouteBeforeSending(t *testing.T) {
	ctx, user, key, vip, _ := tierRelayFixture(t)
	member, calls := b2FakeChannel(t, ctx, "inferred-live", http.StatusOK)
	vip = seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, member)
	if err := db.GetDB().Where("api_key_id = ?", key.ID).Delete(&dbmodel.APIKeyAccessPlan{}).Error; err != nil {
		t.Fatal(err)
	}
	h := &relayHandlerPhases{c: b2GinContext(t), manualOrigin: op.InterventionOrigin{
		UserID: user.ID, APIKeyID: key.ID, PlanID: vip.ID, RequestModel: tierRequestModel, RouteModel: tierRequestModel,
		OwnerMaster: true, RuleID: b2ManualRuleID(t, ctx, &vip), HadMembers: len(vip.MemberChannelIDs) != 0,
		UsedRule: true, Pairs: []op.InterventionPair{{ChannelID: member.ID, ModelName: b2UpstreamModel}},
	}}
	r := intervention.Resolution{Action: intervention.ActionRetryChannel, ChannelID: member.ID, KeyID: member.Keys[0].ID}
	if _, err := h.verifyManualRescue(r); err != nil {
		t.Fatalf("original pair refused before removal: %v", err)
	}
	if err := db.GetDB().Model(&dbmodel.AccessRouteTarget{}).Where("channel_id = ?", member.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := h.verifyManualRescue(r); !errors.Is(err, errRescueOutsidePlan) || calls.Load() != 0 {
		t.Fatalf("removed target survived current dispatch check: %v", err)
	}
}

func b2ManualRuleID(t *testing.T, ctx context.Context, vip *dbmodel.AccessPlan) int {
	t.Helper()
	_, rule, ok, err := op.AccessPlanGroupForModel(vip, tierRequestModel, ctx)
	if err != nil || !ok || rule == nil || rule.ID == 0 {
		t.Fatalf("missing first-route identity: %+v %v", rule, err)
	}
	return rule.ID
}

func TestManualOriginFreezesExactFirstRuleEvenForPoolFallback(t *testing.T) {
	c := b2GinContext(t)
	c.Set("user", dbmodel.User{ID: 42, DefaultAccessPlanID: 7})
	h := relayHandlerPhases{
		c: c, userID: 42, requestModel: "client",
		originRoute: routeGroupResult{
			Group:           dbmodel.Group{Name: "pool"},
			AccessPlan:      &dbmodel.AccessPlan{ID: 7, MemberChannelIDs: []int{3}},
			AccessRouteRule: &dbmodel.AccessRouteRule{ID: 91, RequestModel: "original-rule"},
		},
	}
	got := h.freezeManualOrigin()
	h.originRoute.AccessRouteRule.ID = 92
	h.originRoute.AccessPlan.MemberChannelIDs = nil
	if got.UsedRule || !got.HadMembers || got.RuleID != 91 || got.RouteModel != "original-rule" || !got.OwnerMaster {
		t.Fatalf("original fallback grant was not frozen: %+v", got)
	}
}
