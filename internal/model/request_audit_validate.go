package model

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/snapshot/auditconfig"
)

var ErrInvalidRequestAuditConfig = auditconfig.ErrInvalidConfig

// ValidateRequestAuditConfig applies the model-owned save contract; runtime
// parsing continues to tolerate legacy enabled-but-incomplete configurations.
//
// 方案维度范围（Track 4）的保存侧口径加在委托之后：auditconfig 不认识 plan_* 字段，
// 先让它逐字给出既有的那套错误（消息与顺序一格不动，见
// internal/snapshot/runtime_test.go 的保存/解析逐字对比），再补只跟新字段有关的三条。
func ValidateRequestAuditConfig(raw string) error {
	if err := auditconfig.Validate(requestAuditScopeCanonical(raw)); err != nil {
		return err
	}
	return validateRequestAuditScopeTargets(raw)
}

// requestAuditScopeTargets 是保存侧要校验的那几个范围字段（读取侧形状见
// requestaudit.Config）。model 不能依赖 relay（internal/archguard 的 model→relay 禁令），
// 所以这里只声明需要校验的字段，不复制整份 schema。
type requestAuditScopeTargets struct {
	Enabled             bool                      `json:"enabled"`
	Scope               string                    `json:"scope"`
	ChannelIDs          []int                     `json:"channel_ids"`
	PlanIDs             []int                     `json:"plan_ids"`
	PlanChannels        []requestAuditPlanChannel `json:"plan_channels"`
	ExcludePlanIDs      []int                     `json:"exclude_plan_ids"`
	ExcludeChannelIDs   []int                     `json:"exclude_channel_ids"`
	ExcludePlanChannels []requestAuditPlanChannel `json:"exclude_plan_channels"`
}

// requestAuditPlanChannel 是 range pair 的保存侧形状：方案 + 渠道必须双正数。
type requestAuditPlanChannel struct {
	PlanID    int `json:"plan_id"`
	ChannelID int `json:"channel_id"`
}

// validateRequestAuditScopeTargets 只校验读侧会**静默丢弃**的那些非法输入：保存时一律
// 拒收，别让管理员以为自己配了「审 7 号渠道」其实存进去的是 0/-1（读侧按丢处理 = 少审）。
//   - 新字段的 ID 列表必须是正整数（0/负数是坏输入，不是"不限"）；
//   - pair 必须双正数（只写一半的目标在语义上不成立）；
//   - 显式 channels/custom 范围至少要有一个**合法**包含目标（全 0/负/空/[null] 都算空，
//     否则读侧就是 scope off，存一份"启用但什么都不审"的配置只会误导人）。
// 历史的 channel_ids 保留既有容忍：混着 0/负数照样能存（读侧归一时丢弃），新字段不享此宽容。
func validateRequestAuditScopeTargets(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	cfg := requestAuditScopeTargets{}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		// 走到这里说明 auditconfig 已经放过了这份 JSON，只有它不认识的新字段类型错了。
		message := strings.ReplaceAll(err.Error(), "auditconfig.", "requestaudit.")
		return fmt.Errorf("%w: %s", ErrInvalidRequestAuditConfig, message)
	}
	for _, field := range []struct {
		name string
		ids  []int
	}{
		{"plan_ids", cfg.PlanIDs},
		{"exclude_plan_ids", cfg.ExcludePlanIDs},
		{"exclude_channel_ids", cfg.ExcludeChannelIDs},
	} {
		for _, id := range field.ids {
			if id <= 0 {
				return fmt.Errorf("%w: %s must only contain positive integers", ErrInvalidRequestAuditConfig, field.name)
			}
		}
	}
	for _, field := range []struct {
		name  string
		pairs []requestAuditPlanChannel
	}{
		{"plan_channels", cfg.PlanChannels},
		{"exclude_plan_channels", cfg.ExcludePlanChannels},
	} {
		for _, pair := range field.pairs {
			if pair.PlanID <= 0 || pair.ChannelID <= 0 {
				return fmt.Errorf("%w: %s entries need a positive plan_id and channel_id", ErrInvalidRequestAuditConfig, field.name)
			}
		}
	}
	if !cfg.Enabled {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Scope)) {
	case "channels", "custom":
		if !hasPositiveAuditTarget(cfg) {
			return fmt.Errorf("%w: channels scope needs at least one channel, plan or plan channel target", ErrInvalidRequestAuditConfig)
		}
	}
	return nil
}

// hasPositiveAuditTarget 报告「包含」侧是否还有读侧认的合法目标：渠道/方案 ID 必须 >0，
// pair 必须双正。不能只看 len()：channel_ids 是历史字段，读取侧容忍混合脏值——
// [0, -1] 或 [null] 归一后一条不剩，读侧就是 scope=off；存进来等于「启用但什么都不审」。
// 新字段（plan_ids / plan_channels）在到这里之前已经严格校验过都是正数/双正 pair，
// 所以这里只需判渠道维度原值里还有没有正数，新字段非空即可（不再重复一套校验）。
func hasPositiveAuditTarget(cfg requestAuditScopeTargets) bool {
	for _, id := range cfg.ChannelIDs {
		if id > 0 {
			return true
		}
	}
	return len(cfg.PlanIDs) > 0 || len(cfg.PlanChannels) > 0
}

// requestAuditScopeCanonical 把 scope 的同义写法落成 auditconfig 认的规范值
// （custom → channels）：读侧（requestaudit.ParseConfig）同样按 channels 读，保存侧不能
// 因为一个同义字就整份配置存不进去。只重写 scope 这一个键，其余字节原样送审，
// 既有错误消息因此逐字不变；除了 custom 以外的任何输入都原样返回（不做无谓重排）。
func requestAuditScopeCanonical(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil || fields == nil {
		return raw
	}
	var scope string
	if err := json.Unmarshal(fields["scope"], &scope); err != nil {
		return raw
	}
	if strings.ToLower(strings.TrimSpace(scope)) != "custom" {
		return raw
	}
	fields["scope"] = json.RawMessage(`"channels"`)
	normalized, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return string(normalized)
}
