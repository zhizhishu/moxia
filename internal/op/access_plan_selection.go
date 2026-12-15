package op

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
)

func AccessPlanSelect(apiKeyID int, headerPlan string, ctx context.Context) (*model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	normalizedHeader := normalizeAccessPlanSlug(headerPlan)
	// 选档是**读路径**：这里绝不补绑、不改写任何 Key 绑定。没有绑定的 Key 只按「主人主档」
	// 只读推导（跟随模式本该物化出来的那一条），推导结果不写回库里。
	bindings, hasBindings, err := keyPlanBindings(apiKeyID, ctx)
	if err != nil {
		return nil, err
	}
	bindings = enabledBindings(bindings)

	if normalizedHeader != "" {
		if hasBindings {
			if len(bindings) == 0 {
				return nil, fmt.Errorf("no access plan is available for this API key")
			}
			for _, binding := range bindings {
				plan, ok := accessPlanCache.Get(binding.AccessPlanID)
				if ok && plan.Enabled && plan.Slug == normalizedHeader {
					return copyAccessPlan(plan), nil
				}
			}
			return nil, fmt.Errorf("access plan %q is not available for this API key", normalizedHeader)
		}
		id, ok := accessPlanSlugCache.Get(normalizedHeader)
		if !ok {
			return nil, fmt.Errorf("access plan %q not found", normalizedHeader)
		}
		plan, ok := accessPlanCache.Get(id)
		if !ok || !plan.Enabled {
			return nil, fmt.Errorf("access plan %q is disabled", normalizedHeader)
		}
		return copyAccessPlan(plan), nil
	}

	// A key whose bound plans are ALL disabled must not have every request hard-fail:
	// that bricks the key (e.g. Cursor shows the full model list but every call 403s)
	// the moment an admin disables the one plan it was bound to. Treat it like an
	// unbound key and fall back to the default plan / model pool — matching the
	// /v1/models LIST path (accessPlansForAPIKeyRoutes returns no-plan → pool). This
	// keeps disabling a single plan from taking a key bound to it fully offline; an
	// explicit header-requested plan (handled above) still errors, since that is a
	// deliberate ask for a specific unavailable plan.
	if hasBindings && len(bindings) == 0 {
		return accessPlanDefault(ctx)
	}
	if len(bindings) > 0 {
		sort.Slice(bindings, func(i, j int) bool {
			if bindings[i].IsDefault != bindings[j].IsDefault {
				return bindings[i].IsDefault
			}
			return bindings[i].AccessPlanID < bindings[j].AccessPlanID
		})
		plan, ok := accessPlanCache.Get(bindings[0].AccessPlanID)
		if ok && plan.Enabled {
			return copyAccessPlan(plan), nil
		}
	}

	return accessPlanDefault(ctx)
}

// AccessPlanSelectStrict 是**转发路径**的选档口径：请求的档（点名的方案头，或这把 Key 的
// 主档）不可用就直接报错，绝不用站点默认档、也绝不拿这一档之外的任何档顶替。
//
// 与 AccessPlanSelect 的差别只有一处：那把 Key 自己的绑定全都不可用（档被停用，或主档失效后
// 只剩待配置的绑定）时，AccessPlanSelect 会回落到站点默认档 —— 那是给「一把档停用别把整把
// Key 的模型清单打死」留的兼容读路径口子；真正发请求时这个回落等于拿管理员没授权给这把 Key
// 的档替它选路。这里一律拒绝（协议 403，且在所有上游调用之前）。
//
// 范围只限「Key 自己有绑定行」的档位化 Key。没有绑定行的 Key（老 Key、空绑定按主人主档只读
// 推导、无主 Key 与内部直调 api_key_id <= 0）沿用 AccessPlanSelect 的存量口径：那条路径本来
// 就没有「谁被授权了哪一档」可查，把它收窄成硬边界等于把所有未显式授权的存量请求打成 403。
func AccessPlanSelectStrict(apiKeyID int, headerPlan string, ctx context.Context) (*model.AccessPlan, error) {
	plan, err := AccessPlanSelect(apiKeyID, headerPlan, ctx)
	if err != nil || apiKeyID <= 0 {
		return plan, err
	}
	if normalizeAccessPlanSlug(headerPlan) != "" {
		// 点名档：AccessPlanSelect 只认「Key 自己的绑定 ∩ 启用中的档」，本来就是严格的。
		return plan, nil
	}
	own, ok := apiKeyAccessPlanCache.Get(apiKeyID)
	if !ok || len(own) == 0 {
		return plan, nil
	}
	// 无头请求要的就是主档：唯一标记默认的那一条。主档不可用（停用 / 待配置 / 歧义）一律拒绝。
	requested, ok := strictMasterBinding(own)
	if !ok {
		return nil, fmt.Errorf("no access plan is available for this API key")
	}
	requestedPlan, ok := accessPlanCache.Get(requested.AccessPlanID)
	if !ok || !requestedPlan.Enabled {
		return nil, fmt.Errorf("access plan %d is not available for this API key", requested.AccessPlanID)
	}
	// 解析出来的不是请求的那一档 = 发生了顶替（站点默认 / 别的档），拒绝而不是照它选路。
	if plan == nil || plan.ID != requestedPlan.ID {
		return nil, fmt.Errorf("access plan %q is not available for this API key", requestedPlan.Slug)
	}
	return plan, nil
}

// strictMasterBinding 取这把 Key 的主档绑定：**唯一**标记默认的那一条。
// 没有默认标记（主档待配置）或有多个默认（歧义）都算「没有主档」，调用方一律拒绝 ——
// 不按 ID 顺序、不按站点默认猜一个顶上。
func strictMasterBinding(bindings []model.APIKeyAccessPlan) (model.APIKeyAccessPlan, bool) {
	master := model.APIKeyAccessPlan{}
	found := false
	for _, binding := range bindings {
		if !binding.IsDefault {
			continue
		}
		if found {
			return model.APIKeyAccessPlan{}, false
		}
		master = binding
		found = true
	}
	return master, found
}

func AccessPlanGroupForModel(plan *model.AccessPlan, requestModel string, ctx context.Context) (model.Group, *model.AccessRouteRule, bool, error) {
	if plan == nil || plan.RouteProfile == nil {
		return model.Group{}, nil, false, nil
	}
	requestModel = model.CleanOneMillionCapabilityModelName(requestModel)
	for _, rule := range plan.RouteProfile.Rules {
		if !strings.EqualFold(model.CleanOneMillionCapabilityModelName(rule.RequestModel), requestModel) {
			continue
		}
		ruleCopy := rule
		normalizeAccessRouteRule(&ruleCopy)
		items := make([]model.GroupItem, 0, len(rule.Targets))
		for _, target := range rule.Targets {
			if !routeTargetVisible(rule.RequestModel, target) {
				continue
			}
			items = append(items, model.GroupItem{
				ChannelID:            target.ChannelID,
				ModelName:            model.CleanOneMillionCapabilityModelName(target.UpstreamModel),
				UpstreamResolved:     true,
				Priority:             target.Priority,
				Weight:               target.Weight,
				RoutingWeight:        target.Weight,
				BillingModelSource:   ruleCopy.BillingModelSource,
				BillingModelOverride: ruleCopy.BillingModelOverride,
			})
		}
		if len(items) == 0 {
			return model.Group{}, &ruleCopy, false, nil
		}
		// 模型池已砍，规则 Mode 是唯一来源；ModeLocked=true 保护画布显式选择不被全局默认覆盖。
		// AccessPlanID 不是库字段（gorm:"-"）：粘性会话与轮询游标按它分作用域，
		// VIP 与 SVIP 并发选同一模型时互不顶掉对方的会话保持与轮询起点。
		return model.Group{
			Name:         model.CleanOneMillionCapabilityModelName(requestModel),
			Mode:         ruleCopy.Mode,
			ModeLocked:   true,
			PlanRoute:    true,
			AccessPlanID: plan.ID,
			Items:        items,
		}, &ruleCopy, true, nil
	}
	return model.Group{}, nil, false, nil
}

func AccessPlanRouteModels(ctx context.Context) ([]string, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	plans := enabledAccessPlans()
	return accessPlanRouteModelsFromPlans(plans), nil
}

func AccessPlanRouteModelsForAPIKey(apiKeyID int, ctx context.Context) ([]string, error) {
	plans, err := accessPlansForAPIKeyRoutes(apiKeyID, ctx)
	if err != nil {
		return nil, err
	}
	return accessPlanRouteModelsFromPlans(plans), nil
}

func AccessPlanRouteModelsForPlan(plan *model.AccessPlan) []string {
	if plan == nil {
		return nil
	}
	return accessPlanRouteModelsFromPlans([]model.AccessPlan{*plan})
}

func accessPlanRouteModelsFromPlans(plans []model.AccessPlan) []string {
	seen := make(map[string]struct{})
	models := make([]string, 0)
	for _, plan := range plans {
		if !plan.Enabled || plan.RouteProfile == nil {
			continue
		}
		for _, rule := range plan.RouteProfile.Rules {
			name := model.CleanOneMillionCapabilityModelName(rule.RequestModel)
			if name == "" {
				continue
			}
			hasAvailableTarget := false
			for _, target := range rule.Targets {
				if routeTargetVisible(name, target) {
					hasAvailableTarget = true
					break
				}
			}
			if !hasAvailableTarget {
				continue
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			models = append(models, name)
		}
	}
	sort.Strings(models)
	return models
}

func enabledAccessPlans() []model.AccessPlan {
	plans := make([]model.AccessPlan, 0, accessPlanCache.Len())
	for _, plan := range accessPlanCache.GetAll() {
		if plan.Enabled {
			plans = append(plans, plan)
		}
	}
	sortAccessPlans(plans)
	return plans
}

func accessPlansForAPIKeyRoutes(apiKeyID int, ctx context.Context) ([]model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	if apiKeyID <= 0 {
		return enabledAccessPlans(), nil
	}

	bindings, hasBindings := apiKeyAccessPlanCache.Get(apiKeyID)
	if !hasBindings || len(bindings) == 0 {
		if err := APIKeyAccessPlanBindDefaultIfEmpty(apiKeyID, ctx); err != nil {
			return nil, err
		}
		bindings, hasBindings = apiKeyAccessPlanCache.Get(apiKeyID)
	}
	if !hasBindings {
		// 未指派用户（主人没有任何授权、也没有确认主档）：不拿站点默认或全档冒充授权。
		// 无主 Key（user_id = 0 的历史夹具）保持原样。
		if ownerHasNoAccessPlan(apiKeyID, ctx) {
			return nil, nil
		}
		return enabledAccessPlans(), nil
	}

	bindings = enabledBindings(bindings)
	if len(bindings) == 0 {
		return nil, nil
	}
	plans := make([]model.AccessPlan, 0, len(bindings))
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok || !plan.Enabled {
			continue
		}
		plans = append(plans, plan)
	}
	sortAccessPlans(plans)
	return plans, nil
}

// Check the live channel too: a plan snapshot may predate the last PATCH.
// Match the rule spelling (not the client's casing) for same-name aliases.
func routeTargetVisible(request string, t model.AccessRouteTarget) bool {
	if !accessRouteTargetAvailable(t) {
		return false
	}
	ch, ok := channelCache.Get(t.ChannelID)
	if !ok || !ch.Enabled {
		return false
	}
	request = model.CleanOneMillionCapabilityModelName(request)
	if _, hidden := model.ChannelHiddenOriginalModelSet(&ch)[strings.ToLower(request)]; !hidden {
		return true
	}
	wire := model.CleanOneMillionCapabilityModelName(t.UpstreamModel)
	mapped, ok := model.ModelMappingLookup(ch.ModelMapping, request)
	return ok && !strings.EqualFold(request, wire) && strings.EqualFold(model.CleanOneMillionCapabilityModelName(mapped), wire)
}

func accessRouteTargetAvailable(target model.AccessRouteTarget) bool {
	if !target.Enabled {
		return false
	}
	channel, ok := channelCache.Get(target.ChannelID)
	if !ok || !channel.Enabled {
		return false
	}

	models := normalizeRouteChannelModels(model.ChannelSelectedModelNames(channel)...)
	if len(models) == 0 {
		return false
	}
	_, ok = models[strings.ToLower(model.CleanOneMillionCapabilityModelName(target.UpstreamModel))]
	return ok
}

func normalizeRouteChannelModels(values ...string) map[string]struct{} {
	models := make(map[string]struct{})
	for _, value := range values {
		for _, modelName := range strings.Split(value, ",") {
			name := strings.ToLower(model.CleanOneMillionCapabilityModelName(modelName))
			if name != "" {
				models[name] = struct{}{}
			}
		}
	}
	return models
}
