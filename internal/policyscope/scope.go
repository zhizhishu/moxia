// Package policyscope 是「访问方案 × 业务渠道」范围的唯一真值：审查范围
// （requestaudit）、脱敏范围（redact_scope 设置）、提示词规则作用域、红队实验都读这一份。
// 只依赖 stdlib，model / op / relay 都能引它，不会形成反向依赖或循环。
//
// 语义要点（共用，改一处就是改全部）：方案是这次请求**落在哪一档**，不是路由成员表，
// 所以「方案内某个渠道」必须 plan + channel 双正数才成立；负规则（exclude_*）永远先扣，
// global 也不例外；脏值只可能让范围变小（少审 / 少脱敏），绝不放大到全站。
package policyscope

import (
	"errors"
	"fmt"
	"strings"
)

// 范围三档：off = 什么目标都不算命中；global = 全站（仍可被负规则扣掉）；
// channels = 只认 channel_ids / plan_ids / plan_channels 三种包含来源的并集。
const (
	ScopeOff      = "off"
	ScopeGlobal   = "global"
	ScopeChannels = "channels"
	// scopeCustom 是 ScopeChannels 的同义写法（同一档：自定义包含并集）。历史/前端配置
	// 可能这样写，读时按 channels 处理，规范值仍是 ScopeChannels。
	scopeCustom = "custom"
)

// ErrInvalidScope 是「范围模式不认识」的唯一哨兵：空串与未知值都是坏输入，
// 调用方用 errors.Is 判定后回 400，不要自己判字符串。
var ErrInvalidScope = errors.New("scope must be off, global or channels")

// PlanChannelTarget 是一条「请求方案 + 业务渠道」范围目标：两个维度都是正数才成立。
type PlanChannelTarget struct {
	PlanID    int `json:"plan_id"`
	ChannelID int `json:"channel_id"`
}

// Scope 是所有范围形状（审查 / 脱敏 / 提示词规则（读）/ 红队）共用的六个字段。
// 三个包含来源（PlanIDs / ChannelIDs / PlanChannels）取并集，三个 exclude 先扣。
type Scope struct {
	Scope               string              `json:"scope"`
	PlanIDs             []int               `json:"plan_ids"`
	ChannelIDs          []int               `json:"channel_ids"`
	PlanChannels        []PlanChannelTarget `json:"plan_channels"`
	ExcludePlanIDs      []int               `json:"exclude_plan_ids"`
	ExcludeChannelIDs   []int               `json:"exclude_channel_ids"`
	ExcludePlanChannels []PlanChannelTarget `json:"exclude_plan_channels"`
}

// NormalizeIDs 去重、去零、去负，保持提交顺序（日志/页面里读起来和人选的一致）；
// 一条合法值都不剩时返回 nil（与「没填」同一个意思，别留一个空但非 nil 的切片）。
func NormalizeIDs(ids []int) []int {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[int]struct{}, len(ids))
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizePlanChannels 去重、丢弃不合法 pair（方案或渠道不是正数），保持提交顺序。
// pair 必须**双正**：只写一半的目标在语义上不成立，读侧直接丢掉（少命中，不多命中）。
func NormalizePlanChannels(pairs []PlanChannelTarget) []PlanChannelTarget {
	if len(pairs) == 0 {
		return nil
	}
	seen := make(map[PlanChannelTarget]struct{}, len(pairs))
	out := make([]PlanChannelTarget, 0, len(pairs))
	for _, pair := range pairs {
		if pair.PlanID <= 0 || pair.ChannelID <= 0 {
			continue
		}
		if _, ok := seen[pair]; ok {
			continue
		}
		seen[pair] = struct{}{}
		out = append(out, pair)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizeScopeMode 归一范围模式：去空白/大小写后只认 off / global / channels，
// custom 落成 channels。空串（旧配置没这个字段）返回 ("", true)，由调用方按自己的历史
// 口径解释（读侧都当 off，保存侧仍可以接受空串）；其余返回 ok=false。
func NormalizeScopeMode(raw string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "":
		return "", true
	case ScopeOff, ScopeGlobal, ScopeChannels:
		return mode, true
	case scopeCustom:
		return ScopeChannels, true
	default:
		return "", false
	}
}

// Normalize 校验模式并把六个切片收敛成规范值。落库/返回前端之前必须过这一关：模式
// 不认识（含空串）返回 ErrInvalidScope；六个切片归一后**一律非 nil**，JSON 里永远是 []。
// channels 档归一后一条包含目标都没有也拒（同 model.ValidateRequestAuditConfig 口径）。
func (s *Scope) Normalize() error {
	if s == nil {
		return ErrInvalidScope
	}
	mode, ok := NormalizeScopeMode(s.Scope)
	if !ok || mode == "" {
		return ErrInvalidScope
	}
	s.Scope = mode
	s.PlanIDs = nonNilIDs(NormalizeIDs(s.PlanIDs))
	s.ChannelIDs = nonNilIDs(NormalizeIDs(s.ChannelIDs))
	s.PlanChannels = nonNilPairs(NormalizePlanChannels(s.PlanChannels))
	s.ExcludePlanIDs = nonNilIDs(NormalizeIDs(s.ExcludePlanIDs))
	s.ExcludeChannelIDs = nonNilIDs(NormalizeIDs(s.ExcludeChannelIDs))
	s.ExcludePlanChannels = nonNilPairs(NormalizePlanChannels(s.ExcludePlanChannels))
	// channels 却一条包含目标都没有 = 没有范围：与审查范围的保存校验同口径当场拒收，
	// 别让「选了范围却什么都不选」以合法值落库。
	if s.Scope == ScopeChannels && !s.HasIncludes() {
		return fmt.Errorf("%w: channels scope needs at least one plan, channel or plan-channel target", ErrInvalidScope)
	}
	return nil
}

// nonNilIDs / nonNilPairs 只把 nil 换成空切片，非空切片原样返回（不复制）。
func nonNilIDs(ids []int) []int {
	if ids == nil {
		return []int{}
	}
	return ids
}

func nonNilPairs(pairs []PlanChannelTarget) []PlanChannelTarget {
	if pairs == nil {
		return []PlanChannelTarget{}
	}
	return pairs
}

// HasIncludes 报告「包含」侧是否还有任何有效目标：渠道/方案 ID 必须 >0，pair 必须双正。
// 直接扫描原始切片，容忍未归一化的脏值（脏值当没选），不建 map、不分配。
func (s Scope) HasIncludes() bool {
	for _, id := range s.ChannelIDs {
		if id > 0 {
			return true
		}
	}
	for _, id := range s.PlanIDs {
		if id > 0 {
			return true
		}
	}
	for _, pair := range s.PlanChannels {
		if pair.PlanID > 0 && pair.ChannelID > 0 {
			return true
		}
	}
	return false
}

// EffectiveMode 是归一后的生效档位：未知值/空串/off 一律 off；channels（含同义词 custom）
// 但一条包含目标都没有 = 等于没选范围，也按 off 读 —— 显式选了范围却什么都不选不该被
// 解释成全站。
func (s Scope) EffectiveMode() string {
	switch strings.ToLower(strings.TrimSpace(s.Scope)) {
	case ScopeGlobal:
		return ScopeGlobal
	case ScopeChannels, scopeCustom:
		if !s.HasIncludes() {
			return ScopeOff
		}
		return ScopeChannels
	default:
		return ScopeOff
	}
}

// Allows 报告（planID, channelID）这个目标是否落在范围内 —— 热路（每个候选渠道一次）。
// 判定顺序：off → 不命中；负规则（整方案 / 整渠道 / 方案内这个渠道）命中 → 不命中；
// global → 命中；channels → ChannelIDs ∪ PlanIDs ∪ PlanChannels 命中才命中。
//
// 零分配：值接收只拷六个切片头；入参 0/负值时相应维度直接不参与（不会误比 0）。
// 去重与去脏值由 Normalize / 读侧归一一次性做完，所以这里原值直比即可。
func (s Scope) Allows(planID, channelID int) bool {
	mode := s.EffectiveMode()
	if mode == ScopeOff {
		return false
	}
	if planID > 0 && ContainsID(s.ExcludePlanIDs, planID) {
		return false
	}
	if channelID > 0 && ContainsID(s.ExcludeChannelIDs, channelID) {
		return false
	}
	if planID > 0 && channelID > 0 && ContainsPlanChannel(s.ExcludePlanChannels, planID, channelID) {
		return false
	}
	if mode == ScopeGlobal {
		return true
	}
	if channelID > 0 && ContainsID(s.ChannelIDs, channelID) {
		return true
	}
	if planID > 0 && ContainsID(s.PlanIDs, planID) {
		return true
	}
	return planID > 0 && channelID > 0 && ContainsPlanChannel(s.PlanChannels, planID, channelID)
}

// ContainsID 报告 id 是否在列表里（原值直比，没归一过的脏值永远不等于正 id）。
func ContainsID(ids []int, id int) bool {
	for _, value := range ids {
		if value == id {
			return true
		}
	}
	return false
}

// ContainsPlanChannel 报告（planID, channelID）这一对是否在 pair 列表里（原值直比）。
func ContainsPlanChannel(pairs []PlanChannelTarget, planID, channelID int) bool {
	for _, pair := range pairs {
		if pair.PlanID == planID && pair.ChannelID == channelID {
			return true
		}
	}
	return false
}
