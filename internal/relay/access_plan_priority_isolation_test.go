package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// VIP / SVIP 方案路由优先级隔离的端到端回归（Lane 6 任务 A / A3）。
//
// 现场拓扑（真实 ID 无法指定，这里用 label→真实 ID 的映射，label 就是任务书里的渠道号）：
//
//	"96" ds-runcomputer ┐                 VIP 的 chat 模型：96(3) > 89(2) > 41(1)
//	"89" mistral        ├─ 同属 VIP/SVIP    SVIP 的 chat 模型：89(3) > 96(2) > 41(1)
//	"41" workbuddy      ┘
//	"site" 全站渠道：只服务同一批模型、不属于任何方案，用来验证「档内不行也绝不外溢」。
//
// 三条渠道在两档里同时是候选，正是「优先级互盖」与「粘性互顶」的现场条件。

const (
	planIsolationChatModel   = "plan-iso-chat-model"   // 主拓扑（mode 6 分层轮询）
	planIsolationStickyModel = "plan-iso-sticky-model" // 粘性隔离（mode 3 填充优先，全程粘性）
	planIsolationCursorModel = "plan-iso-cursor-model" // 同层轮询游标（mode 6，三条同级）
	planIsolationSession     = "plan-iso-session-a"
)

type planIsolationChannel struct {
	channel dbmodel.Channel
	hits    *atomic.Int32
}

type planIsolationFixture struct {
	ctx      context.Context
	vip      dbmodel.AccessPlan
	svip     dbmodel.AccessPlan
	channels map[string]planIsolationChannel
	// vipKey 属于管理员（user_access_plans 为空）并且显式绑 VIP；
	// svipKey 同条件显式绑 SVIP；multiKey 同时绑 VIP+SVIP、默认 VIP，靠 X-Moxia-Plan 选档。
	vipKey   dbmodel.APIKey
	svipKey  dbmodel.APIKey
	multiKey dbmodel.APIKey
	// userVipKey 属于普通用户，按现有授权方式被授予 VIP。
	userVipKey dbmodel.APIKey
}

func (f *planIsolationFixture) id(label string) int { return f.channels[label].channel.ID }

func (f *planIsolationFixture) hit(label string) int32 { return f.channels[label].hits.Load() }

// keyID 返回这条渠道第一条上游 Key 的真实 ID（粘性记录生产里带的就是它）；查不到就是 0。
func (f *planIsolationFixture) keyID(label string) int {
	keys := f.channels[label].channel.Keys
	if len(keys) == 0 {
		return 0
	}
	return keys[0].ID
}

func planIsolationUpstream(t *testing.T, model string) (string, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"plan-iso","object":"chat.completion","model":"` + model +
			`","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(server.Close)
	return server.URL, &hits
}

func planIsolationNewChannel(t *testing.T, ctx context.Context, label, name, baseURL string, models ...string) planIsolationChannel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:     name,
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    strings.Join(models, ","),
		Priority: 1,
		BaseUrls: []dbmodel.BaseUrl{{URL: baseURL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "plan-isolation-upstream-key-" + label}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return planIsolationChannel{channel: channel}
}

func planIsolationTarget(modelName string, channelID, priority int, mode dbmodel.GroupMode) dbmodel.AccessRouteTarget {
	return dbmodel.AccessRouteTarget{
		RequestModel:  modelName,
		ChannelID:     channelID,
		UpstreamModel: modelName,
		Priority:      priority,
		Weight:        1,
		Enabled:       true,
		Mode:          mode,
	}
}

func planIsolationMustBind(t *testing.T, ctx context.Context, plan dbmodel.AccessPlan, targets []dbmodel.AccessRouteTarget) {
	t.Helper()
	if _, err := op.AccessPlanUpdateRouteTargets(plan.ID, targets, ctx); err != nil {
		t.Fatalf("bind route targets of plan %s: %v", plan.Slug, err)
	}
}

func newPlanIsolationFixture(t *testing.T) *planIsolationFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list access plans: %v", err)
	}
	f := &planIsolationFixture{ctx: ctx, channels: map[string]planIsolationChannel{}}
	for _, plan := range plans {
		switch plan.Slug {
		case "vip":
			f.vip = plan
		case "svip":
			f.svip = plan
		}
	}
	if f.vip.ID == 0 || f.svip.ID == 0 || !f.vip.Enabled || !f.svip.Enabled {
		t.Fatalf("fixture requires the enabled seed plans VIP and SVIP")
	}
	if f.vip.RouteProfileID == f.svip.RouteProfileID {
		t.Fatalf("fixture requires per-plan route profiles, both plans share %d", f.vip.RouteProfileID)
	}

	// 真实上游：粘性子用例要真正跑通一次成功转发。
	for _, item := range []struct{ label, name string }{
		{"96", "ds-runcomputer"},
		{"89", "mistral"},
		{"41", "workbuddy"},
	} {
		url, hits := planIsolationUpstream(t, planIsolationStickyModel)
		created := planIsolationNewChannel(t, ctx, item.label, item.name, url,
			planIsolationChatModel, planIsolationStickyModel, planIsolationCursorModel)
		created.hits = hits
		f.channels[item.label] = created
	}
	siteURL, siteHits := planIsolationUpstream(t, planIsolationStickyModel)
	site := planIsolationNewChannel(t, ctx, "site", "plan-iso-site-pool", siteURL,
		planIsolationChatModel, planIsolationStickyModel, planIsolationCursorModel)
	site.hits = siteHits
	f.channels["site"] = site

	// VIP：chat 96(3) > 89(2) > 41(1)（mode 6 数字大的先试）；粘性模型是 mode 3 填充优先，
	// 数字 1 就是「从上往下第一条」→ 89 独占第一层；游标模型三条同级。
	planIsolationMustBind(t, ctx, f.vip, []dbmodel.AccessRouteTarget{
		planIsolationTarget(planIsolationChatModel, f.id("96"), 3, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationChatModel, f.id("89"), 2, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationChatModel, f.id("41"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationStickyModel, f.id("89"), 1, dbmodel.GroupModeFillFirst),
		planIsolationTarget(planIsolationStickyModel, f.id("96"), 2, dbmodel.GroupModeFillFirst),
		planIsolationTarget(planIsolationCursorModel, f.id("96"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationCursorModel, f.id("89"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationCursorModel, f.id("41"), 1, dbmodel.GroupModeSpreadTiered),
	})
	// SVIP：chat 89(3) > 96(2) > 41(1)；粘性模型 96/89 同层同级（ID 小的 96 天然在前，好观察串档）。
	planIsolationMustBind(t, ctx, f.svip, []dbmodel.AccessRouteTarget{
		planIsolationTarget(planIsolationChatModel, f.id("89"), 3, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationChatModel, f.id("96"), 2, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationChatModel, f.id("41"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationStickyModel, f.id("96"), 1, dbmodel.GroupModeFillFirst),
		planIsolationTarget(planIsolationStickyModel, f.id("89"), 1, dbmodel.GroupModeFillFirst),
		planIsolationTarget(planIsolationCursorModel, f.id("96"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationCursorModel, f.id("89"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationCursorModel, f.id("41"), 1, dbmodel.GroupModeSpreadTiered),
	})

	// 管理员主人：user_access_plans 为空（管理员不走用户档位授权），只逐把 Key 显式绑定。
	admin := seedRequestLimitUser(t, ctx)
	var userRows int64
	if err := db.GetDB().WithContext(ctx).Model(&dbmodel.UserAccessPlan{}).
		Where("user_id = ?", admin.ID).Count(&userRows).Error; err != nil {
		t.Fatalf("count admin user access plans: %v", err)
	}
	if userRows != 0 {
		t.Fatalf("fixture: the admin owner must have no user_access_plans, has %d", userRows)
	}
	f.vipKey = seedRequestLimitKey(t, ctx, admin.ID, "sk-moxia-plan-iso-vip")
	f.svipKey = seedRequestLimitKey(t, ctx, admin.ID, "sk-moxia-plan-iso-svip")
	f.multiKey = seedRequestLimitKey(t, ctx, admin.ID, "sk-moxia-plan-iso-multi")
	if err := op.APIKeyAccessPlanSet(f.vipKey.ID, []int{f.vip.ID}, f.vip.ID, ctx); err != nil {
		t.Fatalf("bind vip key: %v", err)
	}
	if err := op.APIKeyAccessPlanSet(f.svipKey.ID, []int{f.svip.ID}, f.svip.ID, ctx); err != nil {
		t.Fatalf("bind svip key: %v", err)
	}
	if err := op.APIKeyAccessPlanSet(f.multiKey.ID, []int{f.vip.ID, f.svip.ID}, f.vip.ID, ctx); err != nil {
		t.Fatalf("bind multi-plan key: %v", err)
	}

	// 普通用户：按现有授权方式授予 VIP（主人授权 + Key 显式绑定）。
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "plan-iso-plain-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create plain user: %v", err)
	}
	if err := op.UserAccessPlanSet(user.ID, []int{f.vip.ID}, f.vip.ID, ctx); err != nil {
		t.Fatalf("grant vip to the plain user: %v", err)
	}
	f.userVipKey = seedRequestLimitKey(t, ctx, user.ID, "sk-moxia-plan-iso-user-vip")
	if err := op.APIKeyAccessPlanSet(f.userVipKey.ID, []int{f.vip.ID}, f.vip.ID, ctx); err != nil {
		t.Fatalf("bind the plain user's vip key: %v", err)
	}
	return f
}

func planIsolationGinContext(t *testing.T, planHeader string) *gin.Context {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Header.Set("Content-Type", "application/json")
	if planHeader != "" {
		c.Request.Header.Set("X-Moxia-Plan", planHeader)
	}
	return c
}

// planIsolationResolve 走生产选路的最窄真实函数（Key + 头 → 方案 → 分组）。
func planIsolationResolve(t *testing.T, apiKeyID int, planHeader, modelName string) routeGroupResult {
	t.Helper()
	result, status, message, err := selectRouteGroup(planIsolationGinContext(t, planHeader), apiKeyID, modelName)
	if err != nil || status != 0 {
		t.Fatalf("resolve %s (header %q) failed: status=%d message=%q err=%v", modelName, planHeader, status, message, err)
	}
	return result
}

// planIsolationFirstCandidate 是「这条方案这次先打哪条渠道」：真实迭代器取首个候选。
func planIsolationFirstCandidate(group dbmodel.Group, apiKeyID int, modelName string) int {
	iter := balancer.NewIteratorWithSession(group, apiKeyID, modelName, "", false)
	if iter == nil || !iter.Next() {
		return 0
	}
	return iter.Item().ChannelID
}

// 断言 1：并发交错解析下，VIP 永远首打 96、SVIP 永远首打 89。
func TestPlanPriorityIsolationConcurrentVIPAndSVIP(t *testing.T) {
	f := newPlanIsolationFixture(t)

	resolveFirst := func(apiKeyID int, want int) {
		result, status, message, err := selectRouteGroup(planIsolationGinContext(t, ""), apiKeyID, planIsolationChatModel)
		if err != nil || status != 0 {
			t.Errorf("concurrent resolve failed: status=%d message=%q err=%v", status, message, err)
			return
		}
		if first := planIsolationFirstCandidate(result.Group, apiKeyID, planIsolationChatModel); first != want {
			t.Errorf("first candidate = %d, want %d", first, want)
		}
	}

	for round := 0; round < 8; round++ {
		var wg sync.WaitGroup
		for worker := 0; worker < 4; worker++ {
			wg.Add(2)
			go func() {
				defer wg.Done()
				resolveFirst(f.vipKey.ID, f.id("96"))
			}()
			go func() {
				defer wg.Done()
				resolveFirst(f.svipKey.ID, f.id("89"))
			}()
		}
		wg.Wait()
	}

	// 多档 Key 靠 X-Moxia-Plan 在 VIP↔SVIP 之间切换：两次解析之间不残留上一档的顺序。
	if first := planIsolationFirstCandidate(planIsolationResolve(t, f.multiKey.ID, "svip", planIsolationChatModel).Group, f.multiKey.ID, planIsolationChatModel); first != f.id("89") {
		t.Fatalf("multi-plan key with X-Moxia-Plan: svip first candidate = %d, want %d", first, f.id("89"))
	}
	if first := planIsolationFirstCandidate(planIsolationResolve(t, f.multiKey.ID, "", planIsolationChatModel).Group, f.multiKey.ID, planIsolationChatModel); first != f.id("96") {
		t.Fatalf("multi-plan key without header first candidate = %d, want %d (its master plan VIP)", first, f.id("96"))
	}
	if first := planIsolationFirstCandidate(planIsolationResolve(t, f.userVipKey.ID, "", planIsolationChatModel).Group, f.userVipKey.ID, planIsolationChatModel); first != f.id("96") {
		t.Fatalf("plain user's VIP key first candidate = %d, want %d", first, f.id("96"))
	}
}

// 断言 2：管理员显式绑定的 Key 是「档位硬边界」——PlanMembersOnly=true，档内全不可用时
// 503 且绝不选到档外全站渠道。
func TestPlanExplicitBindingIsAHardBoundaryForAdminKeys(t *testing.T) {
	f := newPlanIsolationFixture(t)

	for _, tc := range []struct {
		name     string
		apiKeyID int
		planID   int
	}{
		{"admin vip key", f.vipKey.ID, f.vip.ID},
		{"admin svip key", f.svipKey.ID, f.svip.ID},
		{"plain user vip key", f.userVipKey.ID, f.vip.ID},
	} {
		result := planIsolationResolve(t, tc.apiKeyID, "", planIsolationChatModel)
		if !result.PlanMembersOnly {
			t.Fatalf("%s: PlanMembersOnly = false, the plan is not a hard boundary", tc.name)
		}
		if result.AccessPlan == nil || result.AccessPlan.ID != tc.planID {
			t.Fatalf("%s: resolved plan = %+v, want id %d", tc.name, result.AccessPlan, tc.planID)
		}
		if result.Group.AccessPlanID != tc.planID {
			t.Fatalf("%s: group.AccessPlanID = %d, want %d (scoping must ride on the group)", tc.name, result.Group.AccessPlanID, tc.planID)
		}
	}

	// 档内三条渠道全部不可用：全站渠道仍然服务同一模型（否则「不外溢」是空话）。
	for _, label := range []string{"96", "89", "41"} {
		if err := op.ChannelEnabled(f.id(label), false, f.ctx); err != nil {
			t.Fatalf("disable channel %s: %v", label, err)
		}
	}
	pool, err := op.GroupGetEnabledMap(planIsolationChatModel, f.ctx)
	if err != nil {
		t.Fatalf("the out-of-plan pool must still serve the model: %v", err)
	}
	poolHasSite := false
	for _, item := range pool.Items {
		if item.ChannelID == f.id("site") {
			poolHasSite = true
		}
	}
	if !poolHasSite {
		t.Fatalf("fixture: the site-wide channel must be a pool candidate (items=%d)", len(pool.Items))
	}

	result, status, message, err := selectRouteGroup(planIsolationGinContext(t, ""), f.vipKey.ID, planIsolationChatModel)
	if err != nil {
		t.Fatalf("resolve with every member disabled returned an error: %v", err)
	}
	if status != http.StatusServiceUnavailable || !result.AccessRouteUsed || !result.PlanMembersOnly {
		t.Fatalf("with every member unavailable: status=%d used=%v membersOnly=%v message=%q, want 503 inside the plan",
			status, result.AccessRouteUsed, result.PlanMembersOnly, message)
	}
	if len(result.Group.Items) != 0 {
		t.Fatalf("with every member unavailable the plan group still holds %d candidates; leaking outside the plan", len(result.Group.Items))
	}
	if first := planIsolationFirstCandidate(result.Group, f.vipKey.ID, planIsolationChatModel); first != 0 {
		t.Fatalf("first candidate with every member unavailable = %d, want none", first)
	}
}

// 断言 3 + 4：方案级粘性作用域。同一把多档 Key 经 X-Moxia-Plan 在 VIP↔SVIP 之间切换时
// 不串粘性；VIP 作用域写下的粘性记录 SVIP 作用域读不到。
func TestPlanStickyScopeIsolatesPlans(t *testing.T) {
	f := newPlanIsolationFixture(t)
	// 会话保持要开着才有「读粘性」这一半：group.SessionKeepTime 为 0 时回退到全站默认，
	// 默认值本身是 0（= 不粘），所以这里显式给一个窗口。
	if err := op.SettingSetInt(dbmodel.SettingKeySessionKeepTimeDefault, 300); err != nil {
		t.Fatalf("enable the session keep time default: %v", err)
	}
	// 串档判别的方向建立在这一条上：SVIP 的粘性模型两条候选同 Priority，Failover 用 ChannelID
	// 升序定格，所以「96 天然在前」要求它建得比 89 早（本 fixture 的创建顺序就是 96 → 89 → 41）。
	if f.id("96") >= f.id("89") {
		t.Fatalf("fixture requires ds-runcomputer (%d) to sort before mistral (%d)", f.id("96"), f.id("89"))
	}
	router := tierChatRouter()
	body := `{"model":"` + planIsolationStickyModel + `","user":"` + planIsolationSession +
		`","messages":[{"role":"user","content":"hello"}]}`
	sessionKey := hashRouteSessionKey("user", planIsolationSession)

	// VIP：粘性模型 89 独占最高层 → 首打 89，成功后按**方案作用域**写粘性。
	rec := doRequestLimitEndpoint(t, router, http.MethodPost, tierChatPath, f.multiKey.APIKey, "", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("VIP request = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if got := f.hit("89"); got != 1 {
		t.Fatalf("VIP request upstream hits = %d, want 1 (mistral is its top tier)", got)
	}
	if got := f.hit("96"); got != 0 {
		t.Fatalf("VIP request also hit ds-runcomputer %d time(s)", got)
	}
	vipSticky := balancer.GetStickyWithSessionKey(f.multiKey.ID, planIsolationStickyModel,
		balancer.PlanStickySessionKey(f.vip.ID, sessionKey), time.Minute)
	if vipSticky == nil || vipSticky.ChannelID != f.id("89") {
		t.Fatalf("VIP-scope sticky = %+v, want channel %d: the write point must use the plan scope", vipSticky, f.id("89"))
	}
	if svipSticky := balancer.GetStickyWithSessionKey(f.multiKey.ID, planIsolationStickyModel,
		balancer.PlanStickySessionKey(f.svip.ID, sessionKey), time.Minute); svipSticky != nil {
		t.Fatalf("SVIP-scope sticky inherited the VIP record: %+v", svipSticky)
	}
	// 旧的「无作用域」键（planID = 0）同样不串档：下面 SVIP 请求若读到它就会先打 89。
	balancer.SetStickyWithSessionKey(f.multiKey.ID, planIsolationStickyModel,
		balancer.PlanStickySessionKey(0, sessionKey), f.id("89"), f.keyID("89"))

	// SVIP：96/89 同层，96 天然在前。串档的旧行为会把 VIP 粘住的 89 顶上来（同一层的粘性提前），
	// 所以「首打仍是 96」就是「没有串粘性」的可观测证据。
	rec = doRequestLimitEndpoint(t, router, http.MethodPost, tierChatPath, f.multiKey.APIKey, "svip", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("SVIP request = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if got := f.hit("96"); got != 1 {
		t.Fatalf("SVIP request upstream hits on ds-runcomputer = %d, want 1 (VIP sticky must not steer it)", got)
	}
	if got := f.hit("89"); got != 1 {
		t.Fatalf("SVIP request re-hit mistral: hits = %d, want 1 (only the VIP request)", got)
	}

	// 对照：同一作用域内粘性确实生效——在 SVIP 作用域粘 89，下一次 SVIP 请求首打 89。
	balancer.SetStickyWithSessionKey(f.multiKey.ID, planIsolationStickyModel,
		balancer.PlanStickySessionKey(f.svip.ID, sessionKey), f.id("89"), f.keyID("89"))
	rec = doRequestLimitEndpoint(t, router, http.MethodPost, tierChatPath, f.multiKey.APIKey, "svip", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("SVIP sticky request = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if got := f.hit("89"); got != 2 {
		t.Fatalf("SVIP sticky turn upstream hits = %d, want 2 (the SVIP-scope sticky must be honored)", got)
	}
	if got := f.hit("96"); got != 1 {
		t.Fatalf("SVIP sticky turn fell back to ds-runcomputer: hits = %d, want 1", got)
	}
}

// 断言 5：同层轮询游标按方案隔离——推进 VIP 的游标不影响 SVIP 的前进节奏。
//
// 断言与「游标起点」无关（进程级 roundRobinCounters 在本包其它用例 / -count=2 下可能已经走
// 过几格），所以只断言**相对**关系：取 SVIP 的一次结果 s1，再推进 VIP 两步，再取 SVIP 的 s2，
// s2 必须是循环顺序里 s1 的下一个（SVIP 自己只前进了一步）。共用一张游标的旧行为会让 s2
// 落在别的格子上，而不是 s1 的下一个。
func TestPlanRotateCursorIsolationThroughResolvedGroups(t *testing.T) {
	f := newPlanIsolationFixture(t)
	vipResult := planIsolationResolve(t, f.vipKey.ID, "", planIsolationCursorModel)
	svipResult := planIsolationResolve(t, f.svipKey.ID, "", planIsolationCursorModel)
	if vipResult.Group.AccessPlanID != f.vip.ID || svipResult.Group.AccessPlanID != f.svip.ID {
		t.Fatalf("resolved groups lost their plan id: vip=%d svip=%d", vipResult.Group.AccessPlanID, svipResult.Group.AccessPlanID)
	}

	items := vipResult.Group.Items
	// 同一数字层里 PlanRotate 按 ChannelID 升序定格（与 sortByRoutingPriority 的尾键一致）。
	order := make([]int, 0, len(items))
	for _, item := range items {
		order = append(order, item.ChannelID)
	}
	sort.Ints(order)
	if len(order) < 3 {
		t.Fatalf("fixture requires three same-priority cursor candidates, got %v", order)
	}
	nextOf := func(channelID int) int {
		for index, current := range order {
			if current == channelID {
				return order[(index+1)%len(order)]
			}
		}
		return 0
	}

	vipBalancer := balancer.GetBalancerForGroup(vipResult.Group)
	svipBalancer := balancer.GetBalancerForGroup(svipResult.Group)

	svipFirst := svipBalancer.Candidates(items)[0].ChannelID
	vipFirst := vipBalancer.Candidates(items)[0].ChannelID
	vipSecond := vipBalancer.Candidates(items)[0].ChannelID
	if vipSecond != nextOf(vipFirst) {
		t.Fatalf("VIP cursor stepped %d → %d, want %d: one turn must advance exactly one peer",
			vipFirst, vipSecond, nextOf(vipFirst))
	}
	// SVIP 自己只走了一步：VIP 的两步不得把它推走（共用游标会停在别的格子上）。
	if svipSecond := svipBalancer.Candidates(items)[0].ChannelID; svipSecond != nextOf(svipFirst) {
		t.Fatalf("SVIP cursor after two VIP turns: %d → %d, want %d (VIP turns must not advance the SVIP cursor)",
			svipFirst, svipSecond, nextOf(svipFirst))
	}
	if got := vipBalancer.Candidates(items)[0].ChannelID; got != nextOf(vipSecond) {
		t.Fatalf("VIP third turn = %d, want %d (VIP keeps advancing one peer per turn)", got, nextOf(vipSecond))
	}
}

// 断言 5（方案缓存）：改 VIP 的路由目标后，SVIP 的方案快照与首选路由都不变。
func TestPlanRouteEditLeavesTheOtherPlanUntouched(t *testing.T) {
	f := newPlanIsolationFixture(t)
	before := planIsolationPriorities(t, f.ctx, f.svip.ID, planIsolationChatModel)
	svipFirstBefore := planIsolationFirstCandidate(planIsolationResolve(t, f.svipKey.ID, "", planIsolationChatModel).Group, f.svipKey.ID, planIsolationChatModel)
	if svipFirstBefore != f.id("89") {
		t.Fatalf("fixture: SVIP first candidate = %d, want %d", svipFirstBefore, f.id("89"))
	}

	// op 层真实的整表更新：把 VIP 的 chat 顺序倒过来（41 > 89 > 96），其余规则原样带上。
	planIsolationMustBind(t, f.ctx, f.vip, []dbmodel.AccessRouteTarget{
		planIsolationTarget(planIsolationChatModel, f.id("41"), 3, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationChatModel, f.id("89"), 2, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationChatModel, f.id("96"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationStickyModel, f.id("89"), 1, dbmodel.GroupModeFillFirst),
		planIsolationTarget(planIsolationStickyModel, f.id("96"), 2, dbmodel.GroupModeFillFirst),
		planIsolationTarget(planIsolationCursorModel, f.id("96"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationCursorModel, f.id("89"), 1, dbmodel.GroupModeSpreadTiered),
		planIsolationTarget(planIsolationCursorModel, f.id("41"), 1, dbmodel.GroupModeSpreadTiered),
	})

	if got := planIsolationFirstCandidate(planIsolationResolve(t, f.vipKey.ID, "", planIsolationChatModel).Group, f.vipKey.ID, planIsolationChatModel); got != f.id("41") {
		t.Fatalf("VIP first candidate after the edit = %d, want %d (the edit must take effect)", got, f.id("41"))
	}
	if got := planIsolationFirstCandidate(planIsolationResolve(t, f.svipKey.ID, "", planIsolationChatModel).Group, f.svipKey.ID, planIsolationChatModel); got != svipFirstBefore {
		t.Fatalf("SVIP first candidate moved to %d after the VIP edit, want %d", got, svipFirstBefore)
	}
	after := planIsolationPriorities(t, f.ctx, f.svip.ID, planIsolationChatModel)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("SVIP cached route priorities changed with the VIP edit: before=%v after=%v", before, after)
	}
}

// planIsolationPriorities 读缓存快照里某一档「某请求模型」的 渠道→优先级 表。
func planIsolationPriorities(t *testing.T, ctx context.Context, planID int, modelName string) map[int]int {
	t.Helper()
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list access plans: %v", err)
	}
	for _, plan := range plans {
		if plan.ID != planID {
			continue
		}
		priorities := map[int]int{}
		if plan.RouteProfile == nil {
			return priorities
		}
		for _, rule := range plan.RouteProfile.Rules {
			if rule.RequestModel != modelName {
				continue
			}
			for _, target := range rule.Targets {
				priorities[target.ChannelID] = target.Priority
			}
		}
		return priorities
	}
	t.Fatalf("plan %d not found in the cache snapshot", planID)
	return nil
}
