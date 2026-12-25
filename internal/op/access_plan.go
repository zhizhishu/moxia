package op

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/cache"
)

var accessPlanCache = cache.New[int, model.AccessPlan](16)
var accessPlanSlugCache = cache.New[string, int](16)
var apiKeyAccessPlanCache = cache.New[int, []model.APIKeyAccessPlan](16)
var userAccessPlanCache = cache.New[int, []model.UserAccessPlan](16)

// channelAccessPlanReadMu keeps channel-list/channel-get snapshots consistent
// with membership rows: writers hold it across the DB mutation and the channel
// cache refresh, while readers hold RLock across both reads. Lock order is
// userPlanWriteMu -> channelAccessPlanReadMu.
var channelAccessPlanReadMu sync.RWMutex

func lockPlanWrite() {
	userPlanWriteMu.Lock()
	channelAccessPlanReadMu.Lock()
}

func unlockPlanWrite() {
	channelAccessPlanReadMu.Unlock()
	userPlanWriteMu.Unlock()
}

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

func AccessPlanCreate(plan *model.AccessPlan, ctx context.Context) error {
	lockPlanWrite()
	defer unlockPlanWrite()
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
	if plan.DefaultMultiplier > 0 {
		// 显式倍率以前被静默忽略（profile 恒为 1），现在与方案建档同一条事务落库：
		// 失败一起回滚，不会因后续步骤失败而改掉共享 profile 的旧值。
		if err := tx.Model(&model.AccessBillingProfile{}).
			Where("id = ?", plan.BillingProfileID).
			Update("default_multiplier", plan.DefaultMultiplier).Error; err != nil {
			tx.Rollback()
			return err
		}
	} else {
		// 没发（0）就一个字节都不写，只把生效倍率回填给响应：
		// 新建 profile 是 1，同名共享 profile 保持对方现有的倍率，不被「没发」改回 1。
		var profile model.AccessBillingProfile
		if err := tx.First(&profile, plan.BillingProfileID).Error; err == nil {
			plan.DefaultMultiplier = profile.DefaultMultiplier
		}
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
	lockPlanWrite()
	defer unlockPlanWrite()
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
	// 请求次数限制的四列同理：只由 AccessPlanUpdateRequestLimits 写。整行 Save 用的 `plan`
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
	lockPlanWrite()
	defer unlockPlanWrite()
	var affectedChannels []int
	tx := db.GetDB().WithContext(ctx).Begin()
	if tx.Error != nil {
		return tx.Error
	}
	if _, err := lockAccessPlansAndProfilesTx(tx, []int{id}); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Model(&model.AccessPlanChannel{}).Where("plan_id = ?", id).Pluck("channel_id", &affectedChannels).Error; err != nil {
		tx.Rollback()
		return err
	}
	if len(affectedChannels) > 0 {
		if _, err := lockChannelsByIDTx(tx, affectedChannels); err != nil {
			tx.Rollback()
			return err
		}
	}
	// Re-read memberships after locking channels: a channel-side bind that landed
	// while we waited is included in the revision bump set.
	if err := tx.Model(&model.AccessPlanChannel{}).Where("plan_id = ?", id).Pluck("channel_id", &affectedChannels).Error; err != nil {
		tx.Rollback()
		return err
	}
	if len(affectedChannels) > 0 {
		if _, err := lockChannelsByIDTx(tx, affectedChannels); err != nil {
			tx.Rollback()
			return err
		}
	}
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
	if len(affectedChannels) > 0 {
		if _, err := bumpChannelRevisionsTx(tx, affectedChannels); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	for _, channelID := range sortedDistinctChannelPlanIDs(affectedChannels) {
		if err := channelRefreshCacheByID(channelID, ctx); err != nil {
			markChannelSyncPending(channelID, err)
		}
	}
	if err := accessPlanEnsureDefault(ctx); err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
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
	// 请求次数限制（方案层四档覆盖）：0 = 跟随全站默认，负数 / 越界一律拒绝。
	if err := ValidateAccessPlanRequestLimits(plan.RequestLimitRequests, plan.RequestLimitSuccess, plan.RequestLimitTPM, plan.RequestLimitMaxConcurrent); err != nil {
		return err
	}
	// 计费倍率：0 = 本次没发（创建时落默认 1，兼容既有零值调用）；非零值一律按统一口径
	// 校验，非法直接拒绝，绝不在这里改写成 1。真正落库只发生在 AccessPlanCreate 的建档事务里。
	if plan.DefaultMultiplier != 0 {
		if err := ValidateBillingMultiplier(plan.DefaultMultiplier); err != nil {
			return err
		}
	}
	return nil
}

func normalizeAccessPlanSlug(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// ErrInvalidAccessPlanRequestLimit 是方案层四档限速覆盖值（请求数 / 成功数 / TPM / 并发）写入口的
// 统一拒绝错误：handler 用 errors.Is 把它映射成 400（与 ErrInvalidAccessPlanMultiplier 同一套
// 用法）。填错一个数字是请求问题，不能当成服务器故障回 500。
var ErrInvalidAccessPlanRequestLimit = errors.New("invalid access plan request limit")

// ValidateAccessPlanRequestLimits 是方案层四档覆盖值的唯一校验来源：整行 Save / 建档走它，
// 只写四列的 AccessPlanUpdateRequestLimits 也走它：写入口不再各自摆一套尺子。
func ValidateAccessPlanRequestLimits(requests, success, tpm, maxConcurrent int) error {
	if err := model.ValidateRequestLimitCounts(requests, success); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAccessPlanRequestLimit, err)
	}
	if err := model.ValidateRequestLimitTokens(tpm); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAccessPlanRequestLimit, err)
	}
	if err := model.ValidateRequestLimitMaxConcurrent(maxConcurrent); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAccessPlanRequestLimit, err)
	}
	return nil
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
