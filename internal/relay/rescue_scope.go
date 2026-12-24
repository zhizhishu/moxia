package relay

// 救援的「原方案身份」闸门（A01/A02）。
//
// 现场缺陷有两个面，都在这一个文件里收口：
//   - A01 人工救援越档：操作员在实时页能选到全站任何一个 enabled 渠道（前端候选取自整张
//     渠道表，后端 retryIntervention 也只校验「渠道/Key 是 enabled 的」），于是档外渠道可以
//     替这条请求出站——本该只在 VIP 成员里跑的请求被发到了未授权上游；
//   - A02 撤权被降级：救援重选每轮重新选路，撤权后 planMembersOnly 从 true 变成 false，
//     请求不是被终止，而是被**放宽**到全站模型池。
//
// 修法同源：把「请求起始那一次选路的方案身份」固定下来（relayHandlerPhases.originRoute），
// 决议时（handlers.retryIntervention）与真正发出前（verifyManualRescue /
// selectRouteGroupScoped）都用**当前**授权重算一次；不持有就按统一错误终止救援，
// 绝不降级成站点默认档或全站候选。

import (
	"context"
	"net/http"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
)

var (
	// errRescuePlanRevoked：这把 Key 此刻已不再持有请求起始的那一档（撤权/降档/档停用）。
	// 救援必须终止——撤权不是「换一个更宽的档」的许可。
	errRescuePlanRevoked = &localRelayError{
		status:   http.StatusServiceUnavailable,
		code:     "moxia_rescue_revoked",
		strategy: "rescue_revoked",
		message:  "origin access plan is no longer granted to this API key; rescue stopped",
	}
	// errRescueOutsidePlan：操作员选的渠道/模型不在这一档此刻允许的候选里。
	errRescueOutsidePlan = &localRelayError{
		status:   http.StatusServiceUnavailable,
		code:     "moxia_rescue_outside_plan",
		strategy: "rescue_outside_plan",
		message:  "the chosen channel is outside the origin access plan; rescue stopped",
	}
	// errManualRescueKeyQuotaExhausted：人工指定的正是本请求已判「额度永久耗尽」的那把 Key。
	// 不静默改打别的 Key/渠道，也不偷偷重打它——让人看到真实原因（A03）。
	errManualRescueKeyQuotaExhausted = &localRelayError{
		status:   http.StatusServiceUnavailable,
		code:     "moxia_key_quota_exhausted",
		strategy: "manual_rescue_key_quota_exhausted",
		message:  "the selected key has no remaining quota for this request; rescue stopped",
	}
)

// currentAccessPlanByID 取「现在」的这一档（不是请求起始的快照）。
//
// 用 AccessPlanList 而不是新加一个 op 查询：它读的就是 accessPlanCache（按 TTL 刷新的
// 全量快照），而授权重算最多每秒一次，这点开销远低于一次 DB 往返；改档/停用/删档都会在
// 缓存刷新后立刻反映到重算结果上。
func currentAccessPlanByID(planID int, ctx context.Context) (*dbmodel.AccessPlan, bool) {
	if planID <= 0 || ctx == nil {
		return nil, false
	}
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		return nil, false
	}
	for i := range plans {
		if plans[i].ID == planID {
			return &plans[i], true
		}
	}
	return nil, false
}

// Freeze the iterator's actual pairs, not all enabled channels or a later rescue group.
func (h *relayHandlerPhases) freezeManualOrigin() op.InterventionOrigin {
	o := op.InterventionOrigin{
		APIKeyID: h.apiKeyID, UserID: h.userID, RequestModel: h.requestModel,
		RouteModel: h.originRoute.Group.Name,
		Explicit:   h.originRoute.PlanMembersOnly, UsedRule: h.originRoute.AccessRouteUsed,
	}
	if h.originRoute.AccessPlan != nil {
		o.PlanID = h.originRoute.AccessPlan.ID
		o.HadMembers = len(h.originRoute.AccessPlan.MemberChannelIDs) > 0
	}
	if rule := h.originRoute.AccessRouteRule; rule != nil {
		o.RuleID, o.RouteModel = rule.ID, rule.RequestModel
	}
	if o.RouteModel == "" {
		o.RouteModel = h.requestModel
	}
	if !o.Explicit {
		o.OwnerMaster = op.InterventionOwnerMaster(o.UserID, o.PlanID)
		if h.c != nil {
			v, _ := h.c.Get("user")
			if owner, ok := v.(dbmodel.User); ok && owner.ID == o.UserID && o.PlanID > 0 && owner.DefaultAccessPlanID == o.PlanID {
				o.OwnerMaster = true
			}
		}
	}
	if h.internalTestChannel != nil || h.iter == nil {
		return o
	}
	for _, item := range h.iter.CandidatesSnapshot() {
		if item.ChannelID > 0 && item.ModelName != "" && item.UpstreamResolved {
			o.Pairs = append(o.Pairs, op.InterventionPair{ChannelID: item.ChannelID, ModelName: item.ModelName})
		}
	}
	return o
}

// Re-read the same server-side intersection after the operator decides. Pin the wire model
// even for fallback pools: their first route has already applied channel model mapping.
func (h *relayHandlerPhases) verifyManualRescue(r intervention.Resolution) (intervention.Resolution, error) {
	if h == nil || h.c == nil || h.c.Request == nil {
		return r, errRescuePlanRevoked
	}
	options, err := op.InterventionCandidates(h.c.Request.Context(), h.manualOrigin)
	if err != nil {
		return r, errRescuePlanRevoked
	}
	matched, ok := intervention.MatchCandidate(options, r.ChannelID, r.KeyID, r.ModelName)
	if !ok {
		return r, errRescueOutsidePlan
	}
	r.ModelName, r.ModelFromPlan = matched, true
	return r, nil
}
