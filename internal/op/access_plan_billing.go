package op

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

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

func AccessPlanUpdateBillingRules(accessPlanID int, defaultMultiplier float64, rules []model.AccessBillingModelRule, ctx context.Context) (model.AccessPlan, error) {
	// 倍率先整体校验再碰库：任何一条非法就整体拒绝，不能「先删旧规则再报错」留下部分写入。
	if err := validateAccessPlanBillingWrite(defaultMultiplier, rules); err != nil {
		return model.AccessPlan{}, err
	}
	plan, err := accessPlanLoadForWrite(accessPlanID, ctx)
	if err != nil {
		return model.AccessPlan{}, err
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

// normalizeAccessBillingProfile 只做规范化。倍率不在这里改写：0 / 负数以前会被静默
// 改成 1（等于悄悄改账单），现在由 validateAccessBillingProfile 直接拒绝。
func normalizeAccessBillingProfile(profile *model.AccessBillingProfile) {
	if profile == nil {
		return
	}
	profile.Name = strings.TrimSpace(profile.Name)
}

func validateAccessBillingProfile(profile *model.AccessBillingProfile) error {
	if profile == nil {
		return fmt.Errorf("billing profile is required")
	}
	if profile.Name == "" {
		return fmt.Errorf("billing profile name is required")
	}
	if err := ValidateBillingMultiplier(profile.DefaultMultiplier); err != nil {
		return err
	}
	return nil
}

// normalizeAccessBillingModelRule 同理：只规范化模型名，倍率不进这里。
func normalizeAccessBillingModelRule(rule *model.AccessBillingModelRule) {
	if rule == nil {
		return
	}
	rule.ModelName = model.CleanOneMillionCapabilityModelName(rule.ModelName)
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
	if err := ValidateBillingMultiplier(rule.Multiplier); err != nil {
		return err
	}
	return nil
}

// ErrInvalidAccessPlanMultiplier 是计费倍率写入口的统一拒绝错误：handler 用 errors.Is
// 把它映射成 400。倍率填错是请求问题，不能当成服务器故障回 500。
var ErrInvalidAccessPlanMultiplier = errors.New("invalid billing multiplier")

const (
	// 倍率统一口径：有限、> 0、至多 4 位小数（abs(round(v*10000)-v*10000) <= 1e-6）。
	billingMultiplierScale   = 10000
	billingMultiplierEpsilon = 1e-6
)

// ValidateBillingMultiplier 是所有倍率写入口的唯一校验来源。以前 0 / 负数一律被静默
// 改成 1，等于把「填错了」变成「按 1 倍计费」而账单上看不出任何异常 —— 现在一律拒绝。
//
// 小数位一律写成 !(abs(...) <= eps)，且先判 scaled 是否有限：value 极大时
// value*10000 会溢出成 +Inf，round(Inf)-Inf = NaN，而 `NaN > eps` 恒为 false ——
// 用 `> eps` 当拒绝条件会让溢出值直接绕过校验。
func ValidateBillingMultiplier(value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return fmt.Errorf("%w: %v is not a finite number", ErrInvalidAccessPlanMultiplier, value)
	}
	if value <= 0 {
		return fmt.Errorf("%w: %v must be greater than 0", ErrInvalidAccessPlanMultiplier, value)
	}
	scaled := value * billingMultiplierScale
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
		return fmt.Errorf("%w: %v is outside the supported range", ErrInvalidAccessPlanMultiplier, value)
	}
	if !(math.Abs(math.Round(scaled)-scaled) <= billingMultiplierEpsilon) {
		return fmt.Errorf("%w: %v has more than 4 decimal places", ErrInvalidAccessPlanMultiplier, value)
	}
	return nil
}

// validateAccessPlanBillingWrite 校验整表保存的默认倍率和每一条会落库的规则倍率。
// 模型名为空的行本来就会被丢弃，不参与校验（与落库循环同一判据）。
func validateAccessPlanBillingWrite(defaultMultiplier float64, rules []model.AccessBillingModelRule) error {
	if err := ValidateBillingMultiplier(defaultMultiplier); err != nil {
		return err
	}
	for _, rule := range rules {
		modelName := model.CleanOneMillionCapabilityModelName(rule.ModelName)
		if modelName == "" {
			continue
		}
		if err := ValidateBillingMultiplier(rule.Multiplier); err != nil {
			return fmt.Errorf("model %q: %w", modelName, err)
		}
	}
	return nil
}
