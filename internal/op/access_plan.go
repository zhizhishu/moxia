package op

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/utils/cache"
	"gorm.io/gorm"
)

var accessPlanCache = cache.New[int, model.AccessPlan](16)
var accessPlanSlugCache = cache.New[string, int](16)
var apiKeyAccessPlanCache = cache.New[int, []model.APIKeyAccessPlan](16)
var userAccessPlanCache = cache.New[int, []model.UserAccessPlan](16)

func AccessPlanList(ctx context.Context) ([]model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	plans := make([]model.AccessPlan, 0, accessPlanCache.Len())
	for _, plan := range accessPlanCache.GetAll() {
		plans = append(plans, plan)
	}
	sortAccessPlans(plans)
	return plans, nil
}

func AccessRouteProfileList(ctx context.Context) ([]model.AccessRouteProfile, error) {
	profiles := []model.AccessRouteProfile{}
	if err := db.GetDB().WithContext(ctx).Preload("Rules.Targets").Find(&profiles).Error; err != nil {
		return nil, err
	}
	sort.Slice(profiles, func(i, j int) bool {
		return profiles[i].ID < profiles[j].ID
	})
	return profiles, nil
}

func AccessBillingProfileList(ctx context.Context) ([]model.AccessBillingProfile, error) {
	profiles := []model.AccessBillingProfile{}
	if err := db.GetDB().WithContext(ctx).Preload("ModelRules").Find(&profiles).Error; err != nil {
		return nil, err
	}
	sort.Slice(profiles, func(i, j int) bool {
		return profiles[i].ID < profiles[j].ID
	})
	return profiles, nil
}

func AccessPlanCreate(plan *model.AccessPlan, ctx context.Context) error {
	if err := normalizeAccessPlan(plan); err != nil {
		return err
	}
	if err := ensureAccessPlanProfiles(plan, ctx); err != nil {
		return err
	}
	if plan.IsDefault {
		plan.Enabled = true
	}
	wantEnabled := plan.Enabled
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Omit("RouteProfile", "BillingProfile").Create(plan).Error; err != nil {
		tx.Rollback()
		return err
	}
	if !wantEnabled {
		if err := persistDisabledAfterCreate(tx, &model.AccessPlan{}, []int{plan.ID}); err != nil {
			tx.Rollback()
			return err
		}
		plan.Enabled = false
	}
	if plan.IsDefault {
		if err := tx.Model(&model.AccessPlan{}).Where("id <> ?", plan.ID).Update("is_default", false).Error; err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessPlanUpdate(plan *model.AccessPlan, ctx context.Context) error {
	if plan.ID <= 0 {
		return fmt.Errorf("invalid access plan id")
	}
	// 与单用户方案保存共用一把进程内锁：停用 / 启用插不进「选档校验 → 写绑定」中间，
	// 否则会把刚停用的档写进授权。锁序规则见 userPlanWriteMu。
	userPlanWriteMu.Lock()
	defer userPlanWriteMu.Unlock()
	var existing model.AccessPlan
	if err := db.GetDB().WithContext(ctx).First(&existing, plan.ID).Error; err != nil {
		return err
	}
	if plan.RouteProfileID == 0 {
		plan.RouteProfileID = existing.RouteProfileID
	}
	if plan.BillingProfileID == 0 {
		plan.BillingProfileID = existing.BillingProfileID
	}
	if plan.Sort == 0 {
		plan.Sort = existing.Sort
	}
	// 方案保存只管方案和路由：系统提示词三列一律沿用库里的值（改提示词走 AccessPlanUpdatePrompt）。
	// 方案页不再带这些字段，整行 Save 时不能把它们清空。
	keepPlanPrompt(plan, existing)
	// 请求次数限制的两列同理：只由 AccessPlanUpdateRequestLimits 写。整行 Save 用的 `plan`
	// 是请求体绑定来的，老客户端/其它入口只发改了字段的部分体会让它们变成 0（= 跟随全站
	// 默认），等于「改个方案名就把运营配的次数覆盖值清了」——与 H2 同一类回归，这里直接堵死。
	keepPlanRequestLimit(plan, existing)
	if err := normalizeAccessPlan(plan); err != nil {
		return err
	}
	if err := ensureAccessPlanProfiles(plan, ctx); err != nil {
		return err
	}
	if plan.IsDefault {
		plan.Enabled = true
	}
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Omit("RouteProfile", "BillingProfile").Save(plan).Error; err != nil {
		tx.Rollback()
		return err
	}
	if plan.IsDefault {
		if err := tx.Model(&model.AccessPlan{}).Where("id <> ?", plan.ID).Update("is_default", false).Error; err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	if err := accessPlanEnsureDefault(ctx); err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessPlanDelete(id int, ctx context.Context) error {
	if id <= 0 {
		return fmt.Errorf("invalid access plan id")
	}
	// 删档与单用户方案保存互斥（同一把 userPlanWriteMu），且必须在 Begin 之前拿、
	// 在 Commit 与随后的缓存重建之后才放（defer 在函数末尾）：
	// 下面的「按 access_plan_id 扫 user_access_plans → 清 users.default_access_plan_id →
	// 删 api_key_access_plans / access_plan_channels → 删 access_plans」整段扫描与提交都在锁内，
	// 方案 PATCH 不可能在这段中间给同一个档补一条新绑定（否则会留下指向已删档的行）。
	// 回归：TestAccessPlanDeleteVsPlanPatchOrders（停在扫 users 的那条 UPDATE 上，
	// 用 TryLock 证明锁仍被删除方持有，并断言终态无悬空绑定）。
	userPlanWriteMu.Lock()
	defer userPlanWriteMu.Unlock()
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Where("access_plan_id = ?", id).Delete(&model.UserAccessPlan{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Where("access_plan_id = ?", id).Delete(&model.APIKeyAccessPlan{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	// 方案删了，它的显式成员关系也一同清掉，不留指向已不在方案的渠道行。
	if err := tx.Where("plan_id = ?", id).Delete(&model.AccessPlanChannel{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	// 主档落库列不能指着一个已经删掉的方案：这些用户回到「待确认」（交管理员重新确认主档）。
	if err := tx.Table("users").Where("default_access_plan_id = ?", id).
		UpdateColumn("default_access_plan_id", 0).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Delete(&model.AccessPlan{}, id).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	if err := accessPlanEnsureDefault(ctx); err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteProfileCreate(profile *model.AccessRouteProfile, ctx context.Context) error {
	profile.Name = strings.TrimSpace(profile.Name)
	if profile.Name == "" {
		return fmt.Errorf("route profile name is required")
	}
	if err := db.GetDB().WithContext(ctx).Omit("Rules").Create(profile).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteProfileUpdate(profile *model.AccessRouteProfile, ctx context.Context) error {
	if profile.ID <= 0 {
		return fmt.Errorf("invalid route profile id")
	}
	profile.Name = strings.TrimSpace(profile.Name)
	if profile.Name == "" {
		return fmt.Errorf("route profile name is required")
	}
	if err := db.GetDB().WithContext(ctx).Omit("Rules").Save(profile).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteProfileDelete(id int, ctx context.Context) error {
	tx := db.GetDB().WithContext(ctx).Begin()
	var ruleIDs []int
	if err := tx.Model(&model.AccessRouteRule{}).Where("route_profile_id = ?", id).Pluck("id", &ruleIDs).Error; err != nil {
		tx.Rollback()
		return err
	}
	if len(ruleIDs) > 0 {
		if err := tx.Where("route_rule_id IN ?", ruleIDs).Delete(&model.AccessRouteTarget{}).Error; err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Where("route_profile_id = ?", id).Delete(&model.AccessRouteRule{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Delete(&model.AccessRouteProfile{}, id).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteRuleCreate(rule *model.AccessRouteRule, ctx context.Context) error {
	normalizeAccessRouteRule(rule)
	if err := validateAccessRouteRule(rule); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Omit("Targets").Create(rule).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteRuleUpdate(rule *model.AccessRouteRule, ctx context.Context) error {
	if rule.ID <= 0 {
		return fmt.Errorf("invalid route rule id")
	}
	// 同方案保存：路由规则保存不改系统提示词（改提示词走 AccessRouteRuleUpdatePrompt）。
	var existing model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).First(&existing, rule.ID).Error; err != nil {
		return err
	}
	keepRulePrompt(rule, existing)
	normalizeAccessRouteRule(rule)
	if err := validateAccessRouteRule(rule); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Omit("Targets").Save(rule).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteRuleDelete(id int, ctx context.Context) error {
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Where("route_rule_id = ?", id).Delete(&model.AccessRouteTarget{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Delete(&model.AccessRouteRule{}, id).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteTargetCreate(target *model.AccessRouteTarget, ctx context.Context) error {
	normalizeAccessRouteTarget(target)
	if err := validateAccessRouteTarget(target); err != nil {
		return err
	}
	wantDisabled := !target.Enabled
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Error; err != nil {
		return err
	}
	if err := tx.Create(target).Error; err != nil {
		tx.Rollback()
		return err
	}
	// 管理员把一个渠道显式加到某条规则上，就是一条显式成员关系：同一个事务里记进成员表。
	// 不反向加成员，同步（AccessPlanSyncEnabledChannels）就会把它当成档外渠道，一行都不建。
	if err := addAccessPlanMemberForRouteRuleTx(tx, target.RouteRuleID, target.ChannelID); err != nil {
		tx.Rollback()
		return err
	}
	if wantDisabled {
		target.Enabled = false
		if err := restoreDisabledRouteTargets(tx, []model.AccessRouteTarget{*target}, []int{0}); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteTargetUpdate(target *model.AccessRouteTarget, ctx context.Context) error {
	if target.ID <= 0 {
		return fmt.Errorf("invalid route target id")
	}
	normalizeAccessRouteTarget(target)
	if err := validateAccessRouteTarget(target); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Save(target).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteTargetDelete(id int, ctx context.Context) error {
	if err := db.GetDB().WithContext(ctx).Delete(&model.AccessRouteTarget{}, id).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingProfileCreate(profile *model.AccessBillingProfile, ctx context.Context) error {
	normalizeAccessBillingProfile(profile)
	if err := validateAccessBillingProfile(profile); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Omit("ModelRules").Create(profile).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingProfileUpdate(profile *model.AccessBillingProfile, ctx context.Context) error {
	if profile.ID <= 0 {
		return fmt.Errorf("invalid billing profile id")
	}
	normalizeAccessBillingProfile(profile)
	if err := validateAccessBillingProfile(profile); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Omit("ModelRules").Save(profile).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingProfileDelete(id int, ctx context.Context) error {
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Where("billing_profile_id = ?", id).Delete(&model.AccessBillingModelRule{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Delete(&model.AccessBillingProfile{}, id).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingModelRuleCreate(rule *model.AccessBillingModelRule, ctx context.Context) error {
	normalizeAccessBillingModelRule(rule)
	if err := validateAccessBillingModelRule(rule); err != nil {
		return err
	}
	wantDisabled := !rule.Enabled
	if err := db.GetDB().WithContext(ctx).Create(rule).Error; err != nil {
		return err
	}
	if wantDisabled {
		rule.Enabled = false
		if err := restoreDisabledBillingRules(db.GetDB().WithContext(ctx), []model.AccessBillingModelRule{*rule}, []int{0}); err != nil {
			return err
		}
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingModelRuleUpdate(rule *model.AccessBillingModelRule, ctx context.Context) error {
	if rule.ID <= 0 {
		return fmt.Errorf("invalid billing model rule id")
	}
	normalizeAccessBillingModelRule(rule)
	if err := validateAccessBillingModelRule(rule); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Save(rule).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingModelRuleDelete(id int, ctx context.Context) error {
	if err := db.GetDB().WithContext(ctx).Delete(&model.AccessBillingModelRule{}, id).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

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
			if !accessRouteTargetAvailable(target) {
				continue
			}
			items = append(items, model.GroupItem{
				ChannelID:            target.ChannelID,
				ModelName:            model.CleanOneMillionCapabilityModelName(target.UpstreamModel),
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
		return model.Group{
			Name:       model.CleanOneMillionCapabilityModelName(requestModel),
			Mode:       ruleCopy.Mode,
			ModeLocked: true,
			PlanRoute:  true,
			Items:      items,
		}, &ruleCopy, true, nil
	}
	return model.Group{}, nil, false, nil
}

// AccessPlanSyncEnabledChannels reconciles channel targets for every access plan
// that has a route profile, regardless of plan enabled state or AutoSyncChannels.
// AutoSyncChannels remains an API-compatible field and does not gate this path.
//
// For each existing route rule it:
//   - removes targets whose channel is disabled or no longer serves the model
//   - deduplicates same-rule/same-channel rows, keeping the lowest target ID
//   - updates surviving UpstreamModel to the current served name
//   - adds missing targets, but only for the plan's explicit member channels
//   - spread: all desired priorities = 1 and PriorityOverridden = false
//   - fill-first without override: priorities 1..N by ascending channel ID
//   - fill-first with override: preserves survivor order and appends after max priority
//
// 显式成员是这条同步的硬边界：没有 (plan_id, channel_id) 成员关系的渠道，同步**一行目标都不建**。
// 「渠道启用了 + 模型对得上」不等于「这个方案要它」—— 按那个口径补行，等于把全站渠道默认塞进
// 每个方案（VIP 的请求能打到只有 SVIP 才该用的渠道）。没勾选的渠道只留给管理员逐档确认。
// 旧的自动目标行不因「不是成员」被删（没有可靠来源，删掉等于替管理员改存量路由），但停用/删除/
// 不再服务该模型的渠道仍按原口径清理。
//
// Missing rules are created from served request models using the global
// route_mode_override default (spread or fill_first), again only for channels the
// plan explicitly lists as members — a model served solely by non-member channels
// never grows a rule here.
func AccessPlanSyncEnabledChannels(ctx context.Context) error {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return err
	}

	allChannels := channelCache.GetAll()
	// Fail-safe: an empty channel cache almost certainly means it isn't loaded yet.
	if len(allChannels) == 0 {
		return nil
	}

	type servedModel struct {
		request  string
		upstream string
	}

	enabledByID := make(map[int]map[string]servedModel)
	for _, ch := range allChannels {
		if !ch.Enabled {
			continue
		}
		served := make(map[string]servedModel)
		selectedSet := make(map[string]struct{})
		for _, name := range model.ChannelSelectedModelNames(ch) {
			clean := model.CleanOneMillionCapabilityModelName(name)
			if key := strings.ToLower(clean); key != "" {
				served[key] = servedModel{request: clean, upstream: clean}
				selectedSet[key] = struct{}{}
			}
		}
		// Honor the channel's model_mapping: each mapping key is an additional
		// client-facing model this channel serves, rewritten to the mapped upstream
		// name on the wire. This is what lets a mapped channel (e.g. an upstream whose
		// upstream name is "provider/deepseek-v4-pro") join the pool's canonical
		// "deepseek-v4-pro" route on the canvas/plan instead of sitting alone under
		// its upstream alias.
		for clientName, upstreamName := range ch.ModelMapping {
			clientClean := model.CleanOneMillionCapabilityModelName(clientName)
			upstreamClean := model.CleanOneMillionCapabilityModelName(upstreamName)
			key := strings.ToLower(clientClean)
			if key == "" || upstreamClean == "" {
				continue
			}
			if _, servesUpstream := selectedSet[strings.ToLower(upstreamClean)]; !servesUpstream {
				continue
			}
			served[key] = servedModel{request: clientClean, upstream: upstreamClean}
		}
		if len(served) > 0 {
			enabledByID[ch.ID] = served
		}
	}

	channelIDs := make([]int, 0, len(enabledByID))
	for id := range enabledByID {
		channelIDs = append(channelIDs, id)
	}
	sort.Ints(channelIDs)

	overrideRaw, _ := SettingGetString(model.SettingKeyRouteModeOverride)
	// Route-target default mirrors the relay's "spread unless overridden" contract:
	// empty/unknown → spread (round-robin); only an explicit fill_first override
	// concentrates onto the priority order.
	globalDefaultMode := model.GroupModeSpread
	switch strings.ToLower(strings.TrimSpace(overrideRaw)) {
	case "spread":
		globalDefaultMode = model.GroupModeSpread
	case "fill_first":
		globalDefaultMode = model.GroupModeFillFirst
	}

	// 显式成员快照：没有这一行的渠道不得被同步补进目标侧（见上方注释）。
	membersByPlan, err := accessPlanMemberChannelIDsByPlan(db.GetDB().WithContext(ctx))
	if err != nil {
		return err
	}

	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Error; err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
			panic(r)
		}
	}()

	changed := false

	planMap := accessPlanCache.GetAll()
	plans := make([]model.AccessPlan, 0, len(planMap))
	for _, p := range planMap {
		plans = append(plans, p)
	}
	sort.Slice(plans, func(i, j int) bool {
		return plans[i].ID < plans[j].ID
	})
	for _, plan := range plans {
		if plan.RouteProfile == nil {
			continue
		}
		// 这个档的成员集合。空集合 = 一个渠道都没勾选过：同步只能做清理，不能新建目标行。
		members := membersByPlan[plan.ID]

		rules := make([]model.AccessRouteRule, len(plan.RouteProfile.Rules))
		copy(rules, plan.RouteProfile.Rules)
		sort.Slice(rules, func(i, j int) bool {
			return rules[i].ID < rules[j].ID
		})

		existingRuleModels := make(map[string]struct{}, len(rules))

		for _, rule := range rules {
			ruleModel := strings.ToLower(model.CleanOneMillionCapabilityModelName(rule.RequestModel))
			if ruleModel == "" {
				continue
			}
			existingRuleModels[ruleModel] = struct{}{}

			targets := make([]model.AccessRouteTarget, len(rule.Targets))
			copy(targets, rule.Targets)
			sort.Slice(targets, func(i, j int) bool {
				return targets[i].ID < targets[j].ID
			})

			var survivors []model.AccessRouteTarget
			seenChannel := make(map[int]bool)
			for _, t := range targets {
				chModels, enabled := enabledByID[t.ChannelID]
				sm, serves := chModels[ruleModel]
				if !enabled || !serves || seenChannel[t.ChannelID] {
					if err := tx.Delete(&model.AccessRouteTarget{}, t.ID).Error; err != nil {
						tx.Rollback()
						return err
					}
					changed = true
					continue
				}
				seenChannel[t.ChannelID] = true
				if t.UpstreamModel != sm.upstream {
					if err := tx.Model(&model.AccessRouteTarget{}).Where("id = ?", t.ID).Update("upstream_model", sm.upstream).Error; err != nil {
						tx.Rollback()
						return err
					}
					t.UpstreamModel = sm.upstream
					changed = true
				}
				survivors = append(survivors, t)
			}

			if rule.Mode == model.GroupModeSpread {
				if rule.PriorityOverridden {
					if err := tx.Model(&model.AccessRouteRule{}).Where("id = ?", rule.ID).Update("priority_overridden", false).Error; err != nil {
						tx.Rollback()
						return err
					}
					changed = true
				}
				for _, s := range survivors {
					if s.Priority != 1 {
						if err := tx.Model(&model.AccessRouteTarget{}).Where("id = ?", s.ID).Update("priority", 1).Error; err != nil {
							tx.Rollback()
							return err
						}
						changed = true
					}
				}
			}
			// 分层轮询(6, IsSpreadFamily) 与纯轮询(1) 一样按「新渠道进最低层」补渠道，但绝不重排/清零既有数字：
			// 那些数字是管理员在画布上显式设的分层，被同步抹掉就等于按钮失效（用户 2026-09-30 要求）。
			if rule.Mode.IsSpreadFamily() {
				for _, chID := range channelIDs {
					if !members[chID] {
						// 档外渠道：一行都不建。
						continue
					}
					sm, serves := enabledByID[chID][ruleModel]
					if !serves || seenChannel[chID] {
						continue
					}
					newTarget := model.AccessRouteTarget{
						RouteRuleID:   rule.ID,
						ChannelID:     chID,
						UpstreamModel: sm.upstream,
						Priority:      1,
						Weight:        1,
						Enabled:       true,
					}
					if err := tx.Create(&newTarget).Error; err != nil {
						tx.Rollback()
						return err
					}
					changed = true
				}
			} else {
				if !rule.PriorityOverridden {
					desiredChIDs := make([]int, 0)
					for _, chID := range channelIDs {
						if !members[chID] {
							continue
						}
						if _, serves := enabledByID[chID][ruleModel]; serves {
							desiredChIDs = append(desiredChIDs, chID)
						}
					}
					desiredPriority := make(map[int]int, len(desiredChIDs))
					for idx, chID := range desiredChIDs {
						desiredPriority[chID] = idx + 1
					}
					for _, s := range survivors {
						if !members[s.ChannelID] {
							// 非成员的存量目标行不改数字：desiredPriority 里没有它（取到的 expected 会是 0），
							// 跟着重排就把它写成 0 号优先级了。
							continue
						}
						expected := desiredPriority[s.ChannelID]
						if s.Priority != expected {
							if err := tx.Model(&model.AccessRouteTarget{}).Where("id = ?", s.ID).Update("priority", expected).Error; err != nil {
								tx.Rollback()
								return err
							}
							changed = true
						}
					}
					for _, chID := range desiredChIDs {
						if seenChannel[chID] {
							continue
						}
						sm := enabledByID[chID][ruleModel]
						newTarget := model.AccessRouteTarget{
							RouteRuleID:   rule.ID,
							ChannelID:     chID,
							UpstreamModel: sm.upstream,
							Priority:      desiredPriority[chID],
							Weight:        1,
							Enabled:       true,
						}
						if err := tx.Create(&newTarget).Error; err != nil {
							tx.Rollback()
							return err
						}
						changed = true
					}
				} else {
					hasSurvivor := len(survivors) > 0
					nextPriority := 1
					if hasSurvivor {
						maxP := survivors[0].Priority
						for _, s := range survivors[1:] {
							if s.Priority > maxP {
								maxP = s.Priority
							}
						}
						nextPriority = maxP + 1
					}
					for _, chID := range channelIDs {
						if !members[chID] {
							continue
						}
						sm, serves := enabledByID[chID][ruleModel]
						if !serves || seenChannel[chID] {
							continue
						}
						newTarget := model.AccessRouteTarget{
							RouteRuleID:   rule.ID,
							ChannelID:     chID,
							UpstreamModel: sm.upstream,
							Priority:      nextPriority,
							Weight:        1,
							Enabled:       true,
						}
						nextPriority++
						if err := tx.Create(&newTarget).Error; err != nil {
							tx.Rollback()
							return err
						}
						changed = true
					}
				}
			}
		}

		type missingModelInfo struct {
			key          string
			requestModel string
		}
		missingModels := make(map[string]string)
		for _, chID := range channelIDs {
			if !members[chID] {
				continue
			}
			for mKey, sm := range enabledByID[chID] {
				if _, exists := existingRuleModels[mKey]; exists {
					continue
				}
				if _, seen := missingModels[mKey]; !seen {
					missingModels[mKey] = sm.request
				}
			}
		}

		missingKeys := make([]string, 0, len(missingModels))
		for k := range missingModels {
			missingKeys = append(missingKeys, k)
		}
		sort.Strings(missingKeys)

		for _, mKey := range missingKeys {
			reqModel := missingModels[mKey]
			// 先算出这个模型在成员里的渠道，再建规则：没有任何成员渠道服务该模型时，
			// 连规则都不该长出来（空规则会让画布多一个永远无候选的桶）。
			var ruleChIDs []int
			for _, chID := range channelIDs {
				if !members[chID] {
					continue
				}
				if _, serves := enabledByID[chID][mKey]; serves {
					ruleChIDs = append(ruleChIDs, chID)
				}
			}
			if len(ruleChIDs) == 0 {
				continue
			}
			newRule := model.AccessRouteRule{
				RouteProfileID:     plan.RouteProfile.ID,
				RequestModel:       reqModel,
				Mode:               globalDefaultMode,
				PriorityOverridden: false,
				FallbackMode:       model.AccessRouteFallbackReturnGroup,
				BillingModelSource: model.AccessBillingModelSourceRequest,
				PromptOverrideMode: model.PromptOverrideModeBefore,
			}
			if err := tx.Create(&newRule).Error; err != nil {
				tx.Rollback()
				return err
			}
			changed = true

			for idx, chID := range ruleChIDs {
				sm := enabledByID[chID][mKey]
				p := 1
				if globalDefaultMode != model.GroupModeSpread {
					p = idx + 1
				}
				newTarget := model.AccessRouteTarget{
					RouteRuleID:   newRule.ID,
					ChannelID:     chID,
					UpstreamModel: sm.upstream,
					Priority:      p,
					Weight:        1,
					Enabled:       true,
				}
				if err := tx.Create(&newTarget).Error; err != nil {
					tx.Rollback()
					return err
				}
			}
		}
	}

	if err := tx.Commit().Error; err != nil {
		return err
	}
	if changed {
		return accessPlanRefreshCache(ctx)
	}
	return nil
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
				if accessRouteTargetAvailable(target) {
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

func APIKeyAccessPlanSet(apiKeyID int, planIDs []int, defaultPlanID int, ctx context.Context) error {
	if apiKeyID <= 0 {
		return fmt.Errorf("invalid API key id")
	}
	if err := ensureAPIKeyExists(apiKeyID, ctx); err != nil {
		return err
	}
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil {
		return err
	}
	uniqueIDs := make([]int, 0, len(planIDs)+1)
	seen := make(map[int]struct{}, len(planIDs)+1)
	for _, id := range planIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if defaultPlanID > 0 {
		if _, ok := seen[defaultPlanID]; !ok {
			uniqueIDs = append(uniqueIDs, defaultPlanID)
		}
	}
	if len(uniqueIDs) == 0 {
		return fmt.Errorf("at least one access plan is required")
	}
	// 不猜默认档：没点名就进「待配置」（没有默认），不拿列表第一个顶上。
	if err := ensureAccessPlanCache(ctx); err != nil {
		return err
	}
	allowedPlanIDs, restricted, err := userAllowedAccessPlanIDSet(apiKey.UserID, ctx)
	if err != nil {
		return err
	}
	for _, id := range uniqueIDs {
		plan, ok := accessPlanCache.Get(id)
		if !ok || !plan.Enabled {
			return fmt.Errorf("access plan %d not found or disabled", id)
		}
		if restricted {
			if _, ok := allowedPlanIDs[id]; !ok {
				return fmt.Errorf("access plan %q is not available for API key owner", plan.Slug)
			}
		}
	}

	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Where("api_key_id = ?", apiKeyID).Delete(&model.APIKeyAccessPlan{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	rows := make([]model.APIKeyAccessPlan, 0, len(uniqueIDs))
	for _, id := range uniqueIDs {
		rows = append(rows, model.APIKeyAccessPlan{
			APIKeyID:     apiKeyID,
			AccessPlanID: id,
			IsDefault:    id == defaultPlanID,
		})
	}
	if err := tx.Create(&rows).Error; err != nil {
		tx.Rollback()
		return err
	}
	// 管理员亲手设了子集：这把 Key 从「跟随主人主档」转成显式绑定，以后主人换主档不重写它。
	if err := tx.Model(&model.APIKey{}).Where("id = ?", apiKeyID).
		Update("access_plan_follows_user", false).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

// userTierSelection 是一次「用户主档 + 附加档」选择，已经过 normalizeUserPlanSelection 校验。
// PlanIDs 是用户可用的全部档（主档 + 管理员逐项授予的附加档），Master 是唯一主档
// （0 = 主档待确认：此时绑定里一条默认标记都没有）。
type userTierSelection struct {
	UserID  int
	PlanIDs []int
	Master  int
}

// normalizeUserPlanSelection 把一次选档请求收敛成「去重 + 存在且启用 + 主档必须在集合里」。
//
// 三条硬口径：
//  1. 不可用档一律拒绝（不存在 / 已停用），不静默丢弃；
//  2. 主档绝不猜：只有请求里点名的那个才算，没点名就是待确认（Master = 0），
//     不按价格、ID 顺序、绑定顺序或站点默认挑一个；
//  3. 完全没有给档（planIDs 为空且没有默认）= **未指派**：一条绑定都不写、主档留 0，
//     绝不拿站点默认方案当授权写进库（任务书 §1.1：未指派必须与已授予显式区分）。
//     站点默认只允许作为管理界面的**预选显示**，发起路由请求时只读已授档位 —— 写入端
//     一旦按站点默认补一行，从没被管理员授予过任何档的用户/Key 就凭空「持有」了一个
//     还没人配成员的档：选路据此走硬边界（档内没有这个模型 → 404，且永不回落模型池），
//     所有未显式授权的存量请求会被整体打成 404。
func normalizeUserPlanSelection(userID int, planIDs []int, defaultPlanID int, ctx context.Context) (userTierSelection, error) {
	if userID <= 0 {
		return userTierSelection{}, fmt.Errorf("invalid user id")
	}
	if err := ensureAccessPlanCache(ctx); err != nil {
		return userTierSelection{}, err
	}
	seen := make(map[int]struct{}, len(planIDs)+1)
	ids := make([]int, 0, len(planIDs)+1)
	for _, id := range planIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	master := 0
	if defaultPlanID > 0 {
		master = defaultPlanID
		if _, ok := seen[defaultPlanID]; !ok {
			seen[defaultPlanID] = struct{}{}
			ids = append(ids, defaultPlanID)
		}
	}
	if len(ids) == 0 {
		// 未指派：不写任何绑定、主档 0（applyUserAccessPlanChangeTx 会把这个人的旧绑定清空）。
		return userTierSelection{UserID: userID}, nil
	}
	for _, id := range ids {
		plan, ok := accessPlanCache.Get(id)
		if !ok || !plan.Enabled {
			return userTierSelection{}, fmt.Errorf("access plan %d not found or disabled", id)
		}
	}
	sort.Ints(ids)
	return userTierSelection{UserID: userID, PlanIDs: ids, Master: master}, nil
}

// applyUserAccessPlanChangeTx 在**同一个事务**里写用户档位的三处事实：
//  1. user_access_plans（主档 + 附加档）；
//  2. users.default_access_plan_id（主档落库列）；
//  3. 该用户名下受影响 Key 的绑定（跟随主档 / 显式绑定只留仍授权项）。
//
// 任何一步失败整体回滚：用户信息、用户绑定与 Key 绑定不会一半新一半旧
// （降档写到一半就报错的场景就是这条事务兜住的）。
func applyUserAccessPlanChangeTx(tx *gorm.DB, selection userTierSelection) error {
	if tx == nil {
		return fmt.Errorf("transaction is required")
	}
	if selection.UserID <= 0 {
		return fmt.Errorf("invalid user id")
	}
	if err := tx.Where("user_id = ?", selection.UserID).Delete(&model.UserAccessPlan{}).Error; err != nil {
		return fmt.Errorf("failed to rewrite user access plans: %w", err)
	}
	if len(selection.PlanIDs) > 0 {
		rows := make([]model.UserAccessPlan, 0, len(selection.PlanIDs))
		for _, id := range selection.PlanIDs {
			rows = append(rows, model.UserAccessPlan{
				UserID:       selection.UserID,
				AccessPlanID: id,
				IsDefault:    id == selection.Master,
			})
		}
		if err := tx.Create(&rows).Error; err != nil {
			return fmt.Errorf("failed to write user access plans: %w", err)
		}
	}
	if err := tx.Model(&model.User{}).
		Where("id = ?", selection.UserID).
		Update("default_access_plan_id", selection.Master).Error; err != nil {
		return fmt.Errorf("failed to write user master plan: %w", err)
	}
	return rebuildUserKeyBindingsTx(tx, selection)
}

// rebuildUserKeyBindingsTx 按新授权重建该用户名下 Key 的绑定（与用户主档同一个事务）。
//
//   - 跟随主档的 Key（AccessPlanFollowsUser，含从未绑定过的 Key）：物化成**唯一主档**；
//     主档待确认时清空绑定（进「待配置」，不拿附加档或站点默认顶上）；
//   - 显式绑定的 Key：只保留主人当前仍授权的项；默认项失效就不再写默认（待配置），
//     后续请求继续被拒，直到管理员重新设主档；已停用方案的绑定在主人仍授权时保留。
//
// 只写真正变了的 Key：同一条主档重写（例如只改了备注）不该在 Key 绑定表上制造写风暴。
func rebuildUserKeyBindingsTx(tx *gorm.DB, selection userTierSelection) error {
	var keys []model.APIKey
	if err := tx.Select("id", "user_id", "access_plan_follows_user").
		Where("user_id = ?", selection.UserID).
		Find(&keys).Error; err != nil {
		return fmt.Errorf("failed to load user API keys: %w", err)
	}
	if len(keys) == 0 {
		return nil
	}
	keyIDs := make([]int, 0, len(keys))
	for _, key := range keys {
		keyIDs = append(keyIDs, key.ID)
	}
	var current []model.APIKeyAccessPlan
	if err := tx.Where("api_key_id IN ?", keyIDs).Find(&current).Error; err != nil {
		return fmt.Errorf("failed to load key access plans: %w", err)
	}
	byKey := make(map[int][]model.APIKeyAccessPlan, len(keys))
	for _, binding := range current {
		byKey[binding.APIKeyID] = append(byKey[binding.APIKeyID], binding)
	}
	allowed := make(map[int]struct{}, len(selection.PlanIDs))
	for _, id := range selection.PlanIDs {
		allowed[id] = struct{}{}
	}
	for _, key := range keys {
		existing := byKey[key.ID]
		next := make([]model.APIKeyAccessPlan, 0, len(existing)+1)
		if key.AccessPlanFollowsUser || len(existing) == 0 {
			if selection.Master > 0 {
				next = append(next, model.APIKeyAccessPlan{APIKeyID: key.ID, AccessPlanID: selection.Master, IsDefault: true})
			}
		} else {
			for _, binding := range existing {
				if _, ok := allowed[binding.AccessPlanID]; !ok {
					continue
				}
				next = append(next, model.APIKeyAccessPlan{
					APIKeyID:     key.ID,
					AccessPlanID: binding.AccessPlanID,
					// 默认项只有仍授权才保留；否则这条 Key 进「待配置」（没有默认）。
					IsDefault: binding.IsDefault && selection.Master == binding.AccessPlanID,
				})
			}
		}
		if keyBindingsEqual(existing, next) {
			continue
		}
		if err := tx.Where("api_key_id = ?", key.ID).Delete(&model.APIKeyAccessPlan{}).Error; err != nil {
			return fmt.Errorf("failed to rewrite key %d access plans: %w", key.ID, err)
		}
		if len(next) == 0 {
			continue
		}
		if err := tx.Create(&next).Error; err != nil {
			return fmt.Errorf("failed to write key %d access plans: %w", key.ID, err)
		}
	}
	return nil
}

// keyBindingsEqual 报告两组 Key 绑定是否等价（方案 ID 集合 + 默认项相同）。
func keyBindingsEqual(current, next []model.APIKeyAccessPlan) bool {
	if len(current) != len(next) {
		return false
	}
	set := func(rows []model.APIKeyAccessPlan) map[int]bool {
		out := make(map[int]bool, len(rows))
		for _, row := range rows {
			out[row.AccessPlanID] = out[row.AccessPlanID] || row.IsDefault
		}
		return out
	}
	a, b := set(current), set(next)
	if len(a) != len(b) {
		return false
	}
	for id, isDefault := range a {
		if other, ok := b[id]; !ok || other != isDefault {
			return false
		}
	}
	return true
}

// UserAccessPlanSet 写入一个用户的可用档与主档（单事务原子写：用户绑定 + 主档列 + 受影响 Key）。
//
// 进程内串行化：它与 UserPatch 的方案写入、UserCreate 的建档+绑定、AccessPlanUpdate（启用/停用）、
// AccessPlanDelete、UserDelete 共用同一把 userPlanWriteMu，并从「选档校验」一直持到事务提交、
// 方案缓存重建之后才放（defer 在函数末尾）。锁序仍是 userPlanWriteMu -> lockUser ->
// userAdminAccessMu；本函数不拿后两把，不会成环。
// 批量（UserBatch 的 set_plans）逐个调本函数，所以同样被这把锁串行化，且每个人仍各自提交、
// 各自报结果（一个人失败不拖累其他人，也不合并成一次大事务）。
func UserAccessPlanSet(userID int, planIDs []int, defaultPlanID int, ctx context.Context) error {
	if userID <= 0 {
		return fmt.Errorf("invalid user id")
	}
	userPlanWriteMu.Lock()
	defer userPlanWriteMu.Unlock()
	// 缓存层的快速失败保持原口径：人不存在就直接报 user not found，不进事务。
	if _, err := UserGet(userID); err != nil {
		return err
	}
	selection, err := normalizeUserPlanSelection(userID, planIDs, defaultPlanID, ctx)
	if err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// SQLite(WAL)：首条语句必须是写，先拿整库写锁（理由同 UserPatch / beginUserPlanWriteTx）。
		// 这个探测必须留在调用方这里：它只在事务的**第一条语句**位置有效。
		if tx.Dialector.Name() == "sqlite" {
			if err := beginUserPlanWriteTx(tx, userID); err != nil {
				return err
			}
		}
		return userAccessPlanSetLocked(tx, selection)
	}); err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

// userAccessPlanSetLocked 在**调用方已持有 userPlanWriteMu、且事务已开**的前提下，把一次选档
// 落进库：事务内先确认 users 行还在（ensureUserExistsTx），再按方言验档
// （verifyUserPlanSelectionTx，MySQL/PG 上 FOR UPDATE 锁住档行），最后写绑定 + 主档列 +
// 受影响 Key（applyUserAccessPlanChangeTx）。三道关与 UserPatch 的方案写入完全同源。
//
// 调用方约定：这里绝不再拿 userPlanWriteMu（sync.Mutex 不可重入，再拿就是死锁）；SQLite 的
// 首写探测也不放在这里 —— 探测只在事务第一条语句位置有效，得由调用方按自己的语句顺序做。
func userAccessPlanSetLocked(tx *gorm.DB, selection userTierSelection) error {
	if tx == nil {
		return fmt.Errorf("transaction is required")
	}
	if err := ensureUserExistsTx(tx, selection.UserID); err != nil {
		return err
	}
	if err := verifyUserPlanSelectionTx(tx, selection); err != nil {
		return err
	}
	return applyUserAccessPlanChangeTx(tx, selection)
}

func AccessPlanUpdateBillingRules(accessPlanID int, defaultMultiplier float64, rules []model.AccessBillingModelRule, ctx context.Context) (model.AccessPlan, error) {
	plan, err := accessPlanLoadForWrite(accessPlanID, ctx)
	if err != nil {
		return model.AccessPlan{}, err
	}
	if defaultMultiplier <= 0 {
		defaultMultiplier = 1
	}

	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Model(&model.AccessBillingProfile{}).
		Where("id = ?", plan.BillingProfileID).
		Update("default_multiplier", defaultMultiplier).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	if err := tx.Where("billing_profile_id = ?", plan.BillingProfileID).Delete(&model.AccessBillingModelRule{}).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}

	newRules := make([]model.AccessBillingModelRule, 0, len(rules))
	seen := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		rule.BillingProfileID = plan.BillingProfileID
		normalizeAccessBillingModelRule(&rule)
		if rule.ModelName == "" {
			continue
		}
		key := strings.ToLower(rule.ModelName)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		newRules = append(newRules, rule)
	}
	if len(newRules) > 0 {
		disabled := disabledBillingRuleIndexes(newRules)
		if err := tx.Create(&newRules).Error; err != nil {
			tx.Rollback()
			return model.AccessPlan{}, err
		}
		if err := restoreDisabledBillingRules(tx, newRules, disabled); err != nil {
			tx.Rollback()
			return model.AccessPlan{}, err
		}
	}
	if err := tx.Commit().Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(accessPlanID, ctx)
}

func AccessPlanUpdateRouteTargets(accessPlanID int, targets []model.AccessRouteTarget, ctx context.Context) (model.AccessPlan, error) {
	plan, err := accessPlanLoadForWrite(accessPlanID, ctx)
	if err != nil {
		return model.AccessPlan{}, err
	}

	tx := db.GetDB().WithContext(ctx).Begin()
	var existingRules []model.AccessRouteRule
	if err := tx.Where("route_profile_id = ?", plan.RouteProfileID).Find(&existingRules).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	existingRuleByModel := make(map[string]model.AccessRouteRule, len(existingRules))
	for _, rule := range existingRules {
		existingRuleByModel[strings.ToLower(model.CleanOneMillionCapabilityModelName(rule.RequestModel))] = rule
	}

	var ruleIDs []int
	if err := tx.Model(&model.AccessRouteRule{}).Where("route_profile_id = ?", plan.RouteProfileID).Pluck("id", &ruleIDs).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	if len(ruleIDs) > 0 {
		if err := tx.Where("route_rule_id IN ?", ruleIDs).Delete(&model.AccessRouteTarget{}).Error; err != nil {
			tx.Rollback()
			return model.AccessPlan{}, err
		}
	}
	if err := tx.Where("route_profile_id = ?", plan.RouteProfileID).Delete(&model.AccessRouteRule{}).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}

	type routeBucket struct {
		rule         model.AccessRouteRule
		targets      []model.AccessRouteTarget
		seenChannels map[int]bool
	}
	buckets := make(map[string]*routeBucket)
	order := make([]string, 0)

	// 规则级 mode 只该有一个值：先扫出每个 request_model 桶里第一个**显式**传上来的 mode。
	// 不能只看第一条 target 的 mode —— 建桶时 normalizeAccessRouteRule 会把 0 定成
	// Failover(=优先填充/3)，而下面那条「桶里后来出现别的 mode 就覆盖」的分支因此永远
	// 不触发（死分支）。结果是：裸 API / 手写 JSON 只要同一 request_model 的第一条漏传
	// mode，后面显式传的分层轮询(6) 就被静默存成优先填充 —— 画布看着是分层，选路却按顺位。
	modeByKey := make(map[string]model.GroupMode)
	for _, target := range targets {
		cleanRequest := model.CleanOneMillionCapabilityModelName(strings.TrimSpace(target.RequestModel))
		cleanUpstream := model.CleanOneMillionCapabilityModelName(target.UpstreamModel)
		if cleanRequest == "" || target.ChannelID <= 0 || cleanUpstream == "" {
			continue
		}
		key := strings.ToLower(cleanRequest)
		if _, decided := modeByKey[key]; decided {
			continue
		}
		if target.Mode != 0 {
			modeByKey[key] = target.Mode
		}
	}

	for _, target := range targets {
		target.AccessPlanID = accessPlanID
		normalizeAccessRouteTarget(&target)
		requestModel := strings.TrimSpace(target.RequestModel)
		cleanRequest := model.CleanOneMillionCapabilityModelName(requestModel)
		if cleanRequest == "" || target.ChannelID <= 0 || target.UpstreamModel == "" {
			continue
		}
		key := strings.ToLower(cleanRequest)
		bucket, ok := buckets[key]
		if !ok {
			mode := modeByKey[key]
			if mode == 0 {
				if existing, ok := existingRuleByModel[key]; ok {
					mode = existing.Mode
				}
			}
			if mode == 0 {
				mode = model.GroupModeFillFirst
			}
			rule := model.AccessRouteRule{
				RouteProfileID:        plan.RouteProfileID,
				RequestModel:          cleanRequest,
				Mode:                  mode,
				BillingModelSource:    target.BillingModelSource,
				BillingModelOverride:  model.CleanOneMillionCapabilityModelName(target.BillingModelOverride),
				FallbackMode:          target.FallbackMode,
				SystemPromptOverride:  strings.TrimSpace(target.SystemPromptOverride),
				PromptOverrideMode:    target.PromptOverrideMode,
				PromptOverrideEnabled: target.PromptOverrideEnabled,
				PromptAudience:        target.PromptAudience,
			}
			// 整表保存会删掉重建规则。已有的请求模型沿用原来的系统提示词（方案页不再带），
			// 只有这次新加的请求模型才用请求里带的值。
			if existing, ok := existingRuleByModel[key]; ok {
				keepRulePrompt(&rule, existing)
			}
			normalizeAccessRouteRule(&rule)
			bucket = &routeBucket{
				rule:         rule,
				seenChannels: make(map[int]bool),
			}
			buckets[key] = bucket
			order = append(order, key)
		}

		if bucket.seenChannels[target.ChannelID] {
			continue
		}
		bucket.seenChannels[target.ChannelID] = true

		// 纯轮询(1) 强制并列 —— 它的选路本来就不看条目 Priority。
		// 分层轮询(6) 与优先填充(3) 都保留管理员设的数字（分层轮询数字越大越优先）。
		p := target.Priority
		if bucket.rule.Mode == model.GroupModeSpread {
			p = 1
		} else if p < 1 {
			p = 1
		}

		bucket.targets = append(bucket.targets, model.AccessRouteTarget{
			ChannelID:     target.ChannelID,
			UpstreamModel: target.UpstreamModel,
			Priority:      p,
			Weight:        target.Weight,
			Enabled:       target.Enabled,
		})
	}

	for _, key := range order {
		bucket := buckets[key]
		if bucket.rule.Mode == model.GroupModeSpread {
			bucket.rule.PriorityOverridden = false
		} else {
			// 分层轮询(6) 的数字是管理员显式设定的分层, 必须标 overridden, 否则同步会按
			// 自然顺序重排它。
			bucket.rule.PriorityOverridden = true
		}

		if err := tx.Create(&bucket.rule).Error; err != nil {
			tx.Rollback()
			return model.AccessPlan{}, err
		}
		for i := range bucket.targets {
			bucket.targets[i].RouteRuleID = bucket.rule.ID
		}
		if len(bucket.targets) > 0 {
			disabled := disabledRouteTargetIndexes(bucket.targets)
			if err := tx.Create(&bucket.targets).Error; err != nil {
				tx.Rollback()
				return model.AccessPlan{}, err
			}
			if err := restoreDisabledRouteTargets(tx, bucket.targets, disabled); err != nil {
				tx.Rollback()
				return model.AccessPlan{}, err
			}
		}
	}
	// 方案页整表保存：这次提交里出现的渠道就是这个档显式勾选的成员集合，成员表随同一个事务
	// 整体换掉。少了这一步，刚保存完的档依旧没有成员关系，同步不会再给它建任何目标行。
	memberChannels := make([]int, 0, len(targets))
	for _, target := range targets {
		memberChannels = append(memberChannels, target.ChannelID)
	}
	if err := replaceAccessPlanMembersTx(tx, plan.ID, memberChannels); err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	if err := tx.Commit().Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(accessPlanID, ctx)
}

func APIKeyAccessPlanBindDefaultIfEmpty(apiKeyID int, ctx context.Context) error {
	if apiKeyID <= 0 {
		return fmt.Errorf("invalid API key id")
	}
	if err := ensureAPIKeyExists(apiKeyID, ctx); err != nil {
		return err
	}
	if err := ensureAccessPlanCache(ctx); err != nil {
		return err
	}
	if bindings, ok := apiKeyAccessPlanCache.Get(apiKeyID); ok && len(bindings) > 0 {
		return nil
	}
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil {
		return err
	}
	plan, err := accessPlanDefaultForUser(apiKey.UserID, ctx)
	if err != nil || plan == nil {
		// 主人没有确认的主档（未指派 / 待确认）：不物化绑定，也不拿站点默认冒充授权。
		return err
	}
	row := model.APIKeyAccessPlan{
		APIKeyID:     apiKeyID,
		AccessPlanID: plan.ID,
		IsDefault:    true,
	}
	if err := db.GetDB().WithContext(ctx).Create(&row).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func apiKeyForAccessPlanBinding(apiKeyID int, ctx context.Context) (model.APIKey, error) {
	if apiKey, ok := apiKeyCache.Get(apiKeyID); ok {
		return apiKey, nil
	}
	var apiKey model.APIKey
	if err := db.GetDB().WithContext(ctx).First(&apiKey, apiKeyID).Error; err != nil {
		return model.APIKey{}, fmt.Errorf("API key not found")
	}
	return apiKey, nil
}

// keyPlanBindings 是这把 Key **真正生效**的方案绑定，纯读，绝不写库。
//
// 顺序：
//  1. Key 自己的绑定（存在且非空）——显式绑定与已物化的跟随绑定都走这条；
//  2. 主人已确认的唯一主档——空绑定的 Key（迁移前的遗留、手工导入）按主人授权只读推导；
//  3. 主人没有任何绑定 / 主档待确认——返回 (nil, true)：有主人但没有可用主档，
//     选档不能拿站点默认去冒充授权（第 2 笔的严格路由在这里回 403）；
//  4. 无主 Key（user_id = 0，历史夹具）按站点默认推导，仅为保持存量行为。
//
// hasBindings=false 只表示「这把 Key 不属于任何档案体系」（apiKeyID <= 0 的内部直调），
// 调用方按无 Key 语义处理。
func keyPlanBindings(apiKeyID int, ctx context.Context) ([]model.APIKeyAccessPlan, bool, error) {
	if apiKeyID <= 0 {
		return nil, false, nil
	}
	if bindings, ok := apiKeyAccessPlanCache.Get(apiKeyID); ok && len(bindings) > 0 {
		return bindings, true, nil
	}
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil {
		return nil, false, err
	}
	if apiKey.UserID > 0 {
		if master, ok := userMasterPlanID(apiKey.UserID); ok {
			return []model.APIKeyAccessPlan{{
				APIKeyID:     apiKeyID,
				AccessPlanID: master,
				IsDefault:    true,
			}}, true, nil
		}
		return nil, true, nil
	}
	if plan, err := accessPlanDefault(ctx); err == nil && plan != nil {
		return []model.APIKeyAccessPlan{{
			APIKeyID:     apiKeyID,
			AccessPlanID: plan.ID,
			IsDefault:    true,
		}}, true, nil
	}
	return nil, false, nil
}

// ownerHasNoAccessPlan 报告这把 Key 的主人存在、但一张授权都没有（未指派注册）。
// 无主 Key（user_id = 0）与查不到的 Key 都返回 false：保持存量行为，由调用方按原样处理。
func ownerHasNoAccessPlan(apiKeyID int, ctx context.Context) bool {
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil || apiKey.UserID <= 0 {
		return false
	}
	bindings, ok := userAccessPlanCache.Get(apiKey.UserID)
	return !ok || len(bindings) == 0
}

// userMasterPlanID 只认「唯一且启用」的默认标记（主档），不按 ID 顺序猜。
// 多个默认、默认指向停用/不存在的方案一律当「待确认」（ok=false）。
// 调用方必须已加载方案缓存。
func userMasterPlanID(userID int) (int, bool) {
	if userID <= 0 {
		return 0, false
	}
	bindings, ok := userAccessPlanCache.Get(userID)
	if !ok || len(bindings) == 0 {
		return 0, false
	}
	master := 0
	for _, binding := range bindings {
		if !binding.IsDefault {
			continue
		}
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok || !plan.Enabled || master != 0 {
			return 0, false
		}
		master = binding.AccessPlanID
	}
	return master, master != 0
}

func accessPlanDefaultForUser(userID int, ctx context.Context) (*model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	if userID > 0 {
		// 主档只认唯一默认标记：绑定集里「ID 最小」或「站点默认」都不算这个人的档。
		// 没有确认的主档（未指派 / 待确认）就返回 nil，由调用方按「无档」处理。
		master, ok := userMasterPlanID(userID)
		if !ok {
			return nil, nil
		}
		if plan, ok := accessPlanCache.Get(master); ok && plan.Enabled {
			return copyAccessPlan(plan), nil
		}
		return nil, nil
	}
	return accessPlanDefault(ctx)
}

func userAllowedAccessPlanIDSet(userID int, ctx context.Context) (map[int]struct{}, bool, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, false, err
	}
	if userID <= 0 {
		return nil, false, nil
	}
	bindings, ok := userAccessPlanCache.Get(userID)
	if !ok {
		return nil, false, nil
	}
	allowed := make(map[int]struct{}, len(bindings))
	for _, binding := range enabledUserBindings(bindings) {
		allowed[binding.AccessPlanID] = struct{}{}
	}
	return allowed, true, nil
}

func ensureAPIKeyExists(apiKeyID int, ctx context.Context) error {
	if apiKeyID <= 0 {
		return fmt.Errorf("invalid API key id")
	}
	if _, ok := apiKeyCache.Get(apiKeyID); ok {
		return nil
	}
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.APIKey{}).Where("id = ?", apiKeyID).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return fmt.Errorf("API key not found")
	}
	return nil
}

func attachAPIKeyAccessPlans(apiKey *model.APIKey) {
	if apiKey == nil || apiKey.ID <= 0 {
		return
	}
	bindings, ok := apiKeyAccessPlanCache.Get(apiKey.ID)
	if !ok || len(bindings) == 0 {
		return
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].IsDefault != bindings[j].IsDefault {
			return bindings[i].IsDefault
		}
		return bindings[i].AccessPlanID < bindings[j].AccessPlanID
	})
	apiKey.AccessPlanIDs = make([]int, 0, len(bindings))
	apiKey.AccessPlans = make([]model.AccessPlan, 0, len(bindings))
	apiKey.DefaultAccessPlanID = 0
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok {
			continue
		}
		apiKey.AccessPlanIDs = append(apiKey.AccessPlanIDs, binding.AccessPlanID)
		apiKey.AccessPlans = append(apiKey.AccessPlans, plan)
		if binding.IsDefault {
			apiKey.DefaultAccessPlanID = binding.AccessPlanID
		}
	}
}

func attachUserAccessPlans(user *model.User) {
	if user == nil || user.ID <= 0 {
		return
	}
	bindings, ok := userAccessPlanCache.Get(user.ID)
	if !ok || len(bindings) == 0 {
		return
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].IsDefault != bindings[j].IsDefault {
			return bindings[i].IsDefault
		}
		return bindings[i].AccessPlanID < bindings[j].AccessPlanID
	})
	user.AccessPlanIDs = make([]int, 0, len(bindings))
	user.AccessPlans = make([]model.AccessPlan, 0, len(bindings))
	user.DefaultAccessPlanID = 0
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok {
			continue
		}
		user.AccessPlanIDs = append(user.AccessPlanIDs, binding.AccessPlanID)
		user.AccessPlans = append(user.AccessPlans, plan)
		if binding.IsDefault {
			user.DefaultAccessPlanID = binding.AccessPlanID
		}
	}
}

func accessPlanRefreshCache(ctx context.Context) error {
	if err := accessPlanEnsureSeedDefaults(ctx); err != nil {
		return err
	}
	plans := []model.AccessPlan{}
	if err := db.GetDB().WithContext(ctx).
		Preload("RouteProfile.Rules.Targets").
		Preload("BillingProfile.ModelRules").
		Find(&plans).Error; err != nil {
		return err
	}
	byID := make(map[int]model.AccessPlan, len(plans))
	bySlug := make(map[string]int, len(plans))
	for _, plan := range plans {
		flattenAccessPlan(&plan)
		byID[plan.ID] = plan
		bySlug[plan.Slug] = plan.ID
	}

	bindings := []model.APIKeyAccessPlan{}
	if err := db.GetDB().WithContext(ctx).Find(&bindings).Error; err != nil {
		return err
	}
	byAPIKeyID := make(map[int][]model.APIKeyAccessPlan)
	for _, binding := range bindings {
		byAPIKeyID[binding.APIKeyID] = append(byAPIKeyID[binding.APIKeyID], binding)
	}

	userBindings := []model.UserAccessPlan{}
	if err := db.GetDB().WithContext(ctx).Find(&userBindings).Error; err != nil {
		return err
	}
	byUserID := make(map[int][]model.UserAccessPlan)
	for _, binding := range userBindings {
		byUserID[binding.UserID] = append(byUserID[binding.UserID], binding)
	}

	accessPlanCache.ReplaceAll(byID)
	accessPlanSlugCache.ReplaceAll(bySlug)
	apiKeyAccessPlanCache.ReplaceAll(byAPIKeyID)
	userAccessPlanCache.ReplaceAll(byUserID)
	return nil
}

func accessPlanEnsureSeedDefaults(ctx context.Context) error {
	var existingCount int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Count(&existingCount).Error; err != nil {
		return err
	}
	if existingCount > 0 {
		return accessPlanEnsureDefault(ctx)
	}

	defaults := []struct {
		Slug        string
		DisplayName string
		Sort        int
		IsDefault   bool
	}{
		{Slug: "vip", DisplayName: "VIP", Sort: 10, IsDefault: true},
		{Slug: "svip", DisplayName: "SVIP", Sort: 20},
		{Slug: "ssvip", DisplayName: "SSVIP", Sort: 30},
	}

	for _, item := range defaults {
		routeProfile, err := accessRouteProfileGetOrCreate(item.Slug+" route profile", ctx)
		if err != nil {
			return err
		}
		billingProfile, err := accessBillingProfileGetOrCreate(item.Slug+" billing profile", ctx)
		if err != nil {
			return err
		}
		var count int64
		if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("slug = ?", item.Slug).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		plan := model.AccessPlan{
			Slug:             item.Slug,
			DisplayName:      item.DisplayName,
			Sort:             item.Sort,
			Enabled:          true,
			IsDefault:        item.IsDefault,
			RouteProfileID:   routeProfile.ID,
			BillingProfileID: billingProfile.ID,
		}
		if err := db.GetDB().WithContext(ctx).Create(&plan).Error; err != nil {
			var raced model.AccessPlan
			if findErr := db.GetDB().WithContext(ctx).Where("slug = ?", item.Slug).First(&raced).Error; findErr == nil {
				continue
			}
			return err
		}
	}
	return accessPlanEnsureDefault(ctx)
}

func accessPlanGetCached(id int, ctx context.Context) (model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	plan, ok := accessPlanCache.Get(id)
	if !ok {
		return model.AccessPlan{}, fmt.Errorf("access plan not found")
	}
	return plan, nil
}

func accessPlanLoadForWrite(id int, ctx context.Context) (model.AccessPlan, error) {
	if id <= 0 {
		return model.AccessPlan{}, fmt.Errorf("invalid access plan id")
	}
	var plan model.AccessPlan
	if err := db.GetDB().WithContext(ctx).First(&plan, id).Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := ensureAccessPlanProfiles(&plan, ctx); err != nil {
		return model.AccessPlan{}, err
	}
	if err := db.GetDB().WithContext(ctx).
		Model(&model.AccessPlan{}).
		Where("id = ?", plan.ID).
		Select("route_profile_id", "billing_profile_id").
		Updates(&model.AccessPlan{RouteProfileID: plan.RouteProfileID, BillingProfileID: plan.BillingProfileID}).Error; err != nil {
		return model.AccessPlan{}, err
	}
	return plan, nil
}

func ensureAccessPlanCache(ctx context.Context) error {
	if accessPlanCache.Len() > 0 {
		return nil
	}
	return accessPlanRefreshCache(ctx)
}

func accessPlanDefault(ctx context.Context) (*model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	plans := make([]model.AccessPlan, 0, accessPlanCache.Len())
	for _, plan := range accessPlanCache.GetAll() {
		if plan.Enabled {
			plans = append(plans, plan)
		}
	}
	if len(plans) == 0 {
		return nil, nil
	}
	sortAccessPlans(plans)
	for _, plan := range plans {
		if plan.IsDefault {
			return copyAccessPlan(plan), nil
		}
	}
	return copyAccessPlan(plans[0]), nil
}

func accessPlanEnsureDefault(ctx context.Context) error {
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("enabled = ? AND is_default = ?", true, true).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	var plan model.AccessPlan
	if err := db.GetDB().WithContext(ctx).Where("enabled = ?", true).Order("sort ASC, id ASC").First(&plan).Error; err != nil {
		return nil
	}
	return db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("id = ?", plan.ID).Update("is_default", true).Error
}

func enabledBindings(bindings []model.APIKeyAccessPlan) []model.APIKeyAccessPlan {
	if len(bindings) == 0 {
		return nil
	}
	result := make([]model.APIKeyAccessPlan, 0, len(bindings))
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok || !plan.Enabled {
			continue
		}
		result = append(result, binding)
	}
	return result
}

func enabledUserBindings(bindings []model.UserAccessPlan) []model.UserAccessPlan {
	if len(bindings) == 0 {
		return nil
	}
	result := make([]model.UserAccessPlan, 0, len(bindings))
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok || !plan.Enabled {
			continue
		}
		result = append(result, binding)
	}
	return result
}

func copyAccessPlan(plan model.AccessPlan) *model.AccessPlan {
	p := plan
	return &p
}

func flattenAccessPlan(plan *model.AccessPlan) {
	if plan == nil {
		return
	}
	plan.DefaultMultiplier = 1
	plan.BillingRules = nil
	plan.RouteTargets = nil
	if plan.BillingProfile != nil {
		if plan.BillingProfile.DefaultMultiplier > 0 {
			plan.DefaultMultiplier = plan.BillingProfile.DefaultMultiplier
		}
		plan.BillingRules = make([]model.AccessBillingModelRule, 0, len(plan.BillingProfile.ModelRules))
		for _, rule := range plan.BillingProfile.ModelRules {
			rule.AccessPlanID = plan.ID
			plan.BillingRules = append(plan.BillingRules, rule)
		}
	}
	if plan.RouteProfile != nil {
		for _, rule := range plan.RouteProfile.Rules {
			normalizeAccessRouteRule(&rule)
			for _, target := range rule.Targets {
				target.AccessPlanID = plan.ID
				target.RequestModel = rule.RequestModel
				target.Mode = rule.Mode
				target.BillingModelSource = rule.BillingModelSource
				target.BillingModelOverride = rule.BillingModelOverride
				target.FallbackMode = rule.FallbackMode
				target.SystemPromptOverride = rule.SystemPromptOverride
				target.PromptOverrideMode = rule.PromptOverrideMode
				target.PromptOverrideEnabled = rule.PromptOverrideEnabled
				target.PromptAudience = rule.PromptAudience
				target.PriorityOverridden = rule.PriorityOverridden
				normalizeAccessRouteTarget(&target)
				plan.RouteTargets = append(plan.RouteTargets, target)
			}
		}
	}
}

func sortAccessPlans(plans []model.AccessPlan) {
	sort.Slice(plans, func(i, j int) bool {
		if plans[i].Sort != plans[j].Sort {
			return plans[i].Sort < plans[j].Sort
		}
		return plans[i].ID < plans[j].ID
	})
}

func normalizeAccessPlan(plan *model.AccessPlan) error {
	if plan == nil {
		return fmt.Errorf("access plan is required")
	}
	plan.Slug = normalizeAccessPlanSlug(plan.Slug)
	if plan.Slug == "" {
		return fmt.Errorf("access plan slug is required")
	}
	plan.DisplayName = strings.TrimSpace(plan.DisplayName)
	if plan.DisplayName == "" {
		plan.DisplayName = plan.Slug
	}
	plan.SystemPromptOverride = strings.TrimSpace(plan.SystemPromptOverride)
	model.NormalizePromptOverride(&plan.PromptOverrideEnabled, &plan.PromptOverrideMode, plan.SystemPromptOverride)
	// 请求次数限制（方案层覆盖）：0 = 跟随全站默认，负数一律拒绝。
	if err := model.ValidateRequestLimitCounts(plan.RequestLimitRequests, plan.RequestLimitSuccess); err != nil {
		return err
	}
	return nil
}

func normalizeAccessPlanSlug(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func ensureAccessPlanProfiles(plan *model.AccessPlan, ctx context.Context) error {
	if plan.RouteProfileID == 0 {
		name := plan.DisplayName + " route profile"
		profile, err := accessRouteProfileGetOrCreate(name, ctx)
		if err != nil {
			return err
		}
		plan.RouteProfileID = profile.ID
	}
	if plan.BillingProfileID == 0 {
		name := plan.DisplayName + " billing profile"
		profile, err := accessBillingProfileGetOrCreate(name, ctx)
		if err != nil {
			return err
		}
		plan.BillingProfileID = profile.ID
	}
	return nil
}

func accessRouteProfileGetOrCreate(name string, ctx context.Context) (model.AccessRouteProfile, error) {
	var profile model.AccessRouteProfile
	err := db.GetDB().WithContext(ctx).Where("name = ?", name).First(&profile).Error
	if err == nil {
		return profile, nil
	}
	profile = model.AccessRouteProfile{Name: name}
	if err := db.GetDB().WithContext(ctx).Create(&profile).Error; err != nil {
		if findErr := db.GetDB().WithContext(ctx).Where("name = ?", name).First(&profile).Error; findErr == nil {
			return profile, nil
		}
		return model.AccessRouteProfile{}, err
	}
	return profile, nil
}

func accessBillingProfileGetOrCreate(name string, ctx context.Context) (model.AccessBillingProfile, error) {
	var profile model.AccessBillingProfile
	err := db.GetDB().WithContext(ctx).Where("name = ?", name).First(&profile).Error
	if err == nil {
		return profile, nil
	}
	profile = model.AccessBillingProfile{Name: name, DefaultMultiplier: 1}
	if err := db.GetDB().WithContext(ctx).Create(&profile).Error; err != nil {
		if findErr := db.GetDB().WithContext(ctx).Where("name = ?", name).First(&profile).Error; findErr == nil {
			return profile, nil
		}
		return model.AccessBillingProfile{}, err
	}
	return profile, nil
}

func normalizeAccessRouteRule(rule *model.AccessRouteRule) {
	if rule == nil {
		return
	}
	rule.RequestModel = model.CleanOneMillionCapabilityModelName(rule.RequestModel)
	rule.BillingModelOverride = model.CleanOneMillionCapabilityModelName(rule.BillingModelOverride)
	rule.SystemPromptOverride = strings.TrimSpace(rule.SystemPromptOverride)
	if rule.Mode == 0 {
		rule.Mode = model.GroupModeFailover
	}
	if rule.BillingModelSource == "" {
		rule.BillingModelSource = model.AccessBillingModelSourceRequest
	}
	if rule.FallbackMode == "" {
		rule.FallbackMode = model.AccessRouteFallbackGroup
	}
	model.NormalizePromptOverride(&rule.PromptOverrideEnabled, &rule.PromptOverrideMode, rule.SystemPromptOverride)
}

func validateAccessRouteRule(rule *model.AccessRouteRule) error {
	if rule == nil {
		return fmt.Errorf("route rule is required")
	}
	if rule.RouteProfileID <= 0 {
		return fmt.Errorf("route profile id is required")
	}
	if rule.RequestModel == "" {
		return fmt.Errorf("request model is required")
	}
	switch rule.BillingModelSource {
	case model.AccessBillingModelSourceRequest, model.AccessBillingModelSourceUpstream, model.AccessBillingModelSourceOverride:
	default:
		return fmt.Errorf("invalid billing model source")
	}
	switch rule.FallbackMode {
	case model.AccessRouteFallbackGroup, model.AccessRouteFallbackReturnGroup, model.AccessRouteFallbackNone:
	default:
		return fmt.Errorf("invalid fallback mode")
	}
	if err := validatePromptOverrideMode(rule.PromptOverrideMode); err != nil {
		return err
	}
	return nil
}

func normalizeAccessRouteTarget(target *model.AccessRouteTarget) {
	if target == nil {
		return
	}
	target.RequestModel = model.CleanOneMillionCapabilityModelName(target.RequestModel)
	target.UpstreamModel = model.CleanOneMillionCapabilityModelName(target.UpstreamModel)
	target.BillingModelOverride = model.CleanOneMillionCapabilityModelName(target.BillingModelOverride)
	target.SystemPromptOverride = strings.TrimSpace(target.SystemPromptOverride)
	if target.Weight <= 0 {
		target.Weight = 1
	} else if target.Weight > 1000 {
		target.Weight = 1000
	}
	model.NormalizePromptOverride(&target.PromptOverrideEnabled, &target.PromptOverrideMode, target.SystemPromptOverride)
}

func validateAccessRouteTarget(target *model.AccessRouteTarget) error {
	if target == nil {
		return fmt.Errorf("route target is required")
	}
	if target.RouteRuleID <= 0 {
		return fmt.Errorf("route rule id is required")
	}
	if target.ChannelID <= 0 {
		return fmt.Errorf("channel id is required")
	}
	if target.UpstreamModel == "" {
		return fmt.Errorf("upstream model is required")
	}
	return nil
}

func validatePromptOverrideMode(mode model.PromptOverrideMode) error {
	if model.ValidPromptOverrideMode(mode) {
		return nil
	}
	return fmt.Errorf("invalid prompt override mode")
}

func normalizeAccessBillingProfile(profile *model.AccessBillingProfile) {
	if profile == nil {
		return
	}
	profile.Name = strings.TrimSpace(profile.Name)
	if profile.DefaultMultiplier <= 0 {
		profile.DefaultMultiplier = 1
	}
}

func validateAccessBillingProfile(profile *model.AccessBillingProfile) error {
	if profile == nil {
		return fmt.Errorf("billing profile is required")
	}
	if profile.Name == "" {
		return fmt.Errorf("billing profile name is required")
	}
	return nil
}

func normalizeAccessBillingModelRule(rule *model.AccessBillingModelRule) {
	if rule == nil {
		return
	}
	rule.ModelName = model.CleanOneMillionCapabilityModelName(rule.ModelName)
	if rule.Multiplier <= 0 {
		rule.Multiplier = 1
	}
}

func validateAccessBillingModelRule(rule *model.AccessBillingModelRule) error {
	if rule == nil {
		return fmt.Errorf("billing model rule is required")
	}
	if rule.BillingProfileID <= 0 {
		return fmt.Errorf("billing profile id is required")
	}
	if rule.ModelName == "" {
		return fmt.Errorf("model name is required")
	}
	return nil
}

// keepPlanPrompt copies the stored system prompt columns onto a plan being saved from the
// 方案 page, which no longer edits prompts.
func keepPlanPrompt(plan *model.AccessPlan, existing model.AccessPlan) {
	plan.SystemPromptOverride = existing.SystemPromptOverride
	plan.PromptOverrideMode = existing.PromptOverrideMode
	plan.PromptOverrideEnabled = existing.PromptOverrideEnabled
	plan.PromptAudience = existing.PromptAudience
}

// keepPlanRequestLimit copies the stored 请求次数限制 columns onto a plan being saved from
// the 方案 page, which writes them only through AccessPlanUpdateRequestLimits.
func keepPlanRequestLimit(plan *model.AccessPlan, existing model.AccessPlan) {
	plan.RequestLimitRequests = existing.RequestLimitRequests
	plan.RequestLimitSuccess = existing.RequestLimitSuccess
}

// AccessPlanUpdateRequestLimits writes only a plan's 请求次数限制 override (方案页行内两列).
// Routing, billing and every other column are left exactly as stored; nil = 不改这一项。
// 负数在这里被拒绝（不做静默收敛成 0/不限），上限沿用 model.RequestLimitMaxCount。
func AccessPlanUpdateRequestLimits(planID int, requests, success *int, ctx context.Context) (model.AccessPlan, error) {
	if planID <= 0 {
		return model.AccessPlan{}, fmt.Errorf("invalid access plan id")
	}
	var existing model.AccessPlan
	if err := db.GetDB().WithContext(ctx).First(&existing, planID).Error; err != nil {
		return model.AccessPlan{}, err
	}
	cols := map[string]any{}
	if requests != nil {
		cols["request_limit_requests"] = *requests
	}
	if success != nil {
		cols["request_limit_success"] = *success
	}
	if len(cols) == 0 {
		return accessPlanGetCached(planID, ctx)
	}
	if err := model.ValidateRequestLimitCounts(valueOrZero(requests), valueOrZero(success)); err != nil {
		return model.AccessPlan{}, err
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("id = ?", planID).Updates(cols).Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(planID, ctx)
}

func valueOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// keepRulePrompt is keepPlanPrompt for a route rule.
func keepRulePrompt(rule *model.AccessRouteRule, existing model.AccessRouteRule) {
	rule.SystemPromptOverride = existing.SystemPromptOverride
	rule.PromptOverrideMode = existing.PromptOverrideMode
	rule.PromptOverrideEnabled = existing.PromptOverrideEnabled
	rule.PromptAudience = existing.PromptAudience
}

func promptPatchColumns(patch model.PromptOverridePatch, text string, mode model.PromptOverrideMode, enabled bool, audience model.PromptAudience) (map[string]any, error) {
	text, mode, enabled, err := patch.Apply(text, mode, enabled)
	if err != nil {
		return nil, err
	}
	if patch.PromptAudience != nil {
		if !model.ValidPromptAudience(*patch.PromptAudience) || *patch.PromptAudience == "" {
			return nil, fmt.Errorf("invalid prompt audience")
		}
		audience = *patch.PromptAudience
	}
	if audience == "" {
		audience = model.PromptAudienceAll
	}
	return map[string]any{
		"system_prompt_override":  text,
		"prompt_override_mode":    mode,
		"prompt_override_enabled": enabled,
		"prompt_audience":         audience,
	}, nil
}

// AccessPlanUpdatePrompt writes only a plan's system prompt columns (提示词 page).
// Routing, billing and every other column are left exactly as stored.
func AccessPlanUpdatePrompt(planID int, patch model.PromptOverridePatch, ctx context.Context) (model.AccessPlan, error) {
	if planID <= 0 {
		return model.AccessPlan{}, fmt.Errorf("invalid access plan id")
	}
	var existing model.AccessPlan
	if err := db.GetDB().WithContext(ctx).First(&existing, planID).Error; err != nil {
		return model.AccessPlan{}, err
	}
	cols, err := promptPatchColumns(patch, existing.SystemPromptOverride, existing.PromptOverrideMode, existing.PromptOverrideEnabled, existing.PromptAudience)
	if err != nil {
		return model.AccessPlan{}, err
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("id = ?", planID).Updates(cols).Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(planID, ctx)
}

// AccessRouteRuleUpdatePrompt writes only a route rule's system prompt columns.
func AccessRouteRuleUpdatePrompt(ruleID int, patch model.PromptOverridePatch, ctx context.Context) error {
	if ruleID <= 0 {
		return fmt.Errorf("invalid route rule id")
	}
	var existing model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).First(&existing, ruleID).Error; err != nil {
		return err
	}
	cols, err := promptPatchColumns(patch, existing.SystemPromptOverride, existing.PromptOverrideMode, existing.PromptOverrideEnabled, existing.PromptAudience)
	if err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteRule{}).Where("id = ?", ruleID).Updates(cols).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

// AccessPlanUpdateRoutePrompt writes the system prompt of one route (a plan's request model)
// from the 提示词 page. Rule ids change every time the 方案 page saves the route table, so the
// route is addressed by plan + request model. Only the three prompt columns are written.
func AccessPlanUpdateRoutePrompt(planID int, requestModel string, patch model.PromptOverridePatch, ctx context.Context) (model.AccessPlan, error) {
	plan, err := accessPlanLoadForWrite(planID, ctx)
	if err != nil {
		return model.AccessPlan{}, err
	}
	key := strings.ToLower(model.CleanOneMillionCapabilityModelName(strings.TrimSpace(requestModel)))
	if key == "" {
		return model.AccessPlan{}, fmt.Errorf("request_model is required")
	}
	var rules []model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).Where("route_profile_id = ?", plan.RouteProfileID).Find(&rules).Error; err != nil {
		return model.AccessPlan{}, err
	}
	for _, rule := range rules {
		if strings.ToLower(model.CleanOneMillionCapabilityModelName(rule.RequestModel)) != key {
			continue
		}
		if err := AccessRouteRuleUpdatePrompt(rule.ID, patch, ctx); err != nil {
			return model.AccessPlan{}, err
		}
		return accessPlanGetCached(planID, ctx)
	}
	return model.AccessPlan{}, fmt.Errorf("route %q not found in this plan", requestModel)
}
