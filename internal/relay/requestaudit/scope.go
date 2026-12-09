// requestaudit 的设置形状（Config/Rule/OpenAIConfig）、读取侧规范化（ParseConfig）
// 与「要不要审」的唯一判据（AuditsTarget）。
//
// 从 requestaudit.go 拆出来只为守住单文件 ≤500 行（Track 4 加了方案维度范围）：
// 判官逻辑（Auditor/AuditRequest）与指纹缓存仍在 requestaudit.go。
//
// 范围只决定 gate，**绝不进指纹缓存键**：同一份取样问同一个裁判，换渠道/换方案都该命中
// 同一条结论（见 requestaudit.go fingerprint 的说明）。
package requestaudit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 审查范围三档（next-1129b 第 6 件）：哪一类业务渠道要审，与「决策模型渠道」
// （Config.ChannelID，问谁判）是两件事，别混。
const (
	// ScopeOff 关闭：不审查。旧配置没有 scope 字段时也按这一档处理——原先只有少数
	// api key 开了审查，直接把那批规则当成全站规则会把影响面放大到所有流量。
	ScopeOff = "off"
	// ScopeGlobal 全局：所有业务转发渠道都审（聊天/图片/raw/视频/MJ/异步等独立入口）。
	ScopeGlobal = "global"
	// ScopeChannels 指定范围：三种「包含」来源（channel_ids / plan_ids / plan_channels）
	// 取并集，命中才审。
	ScopeChannels = "channels"
	// scopeCustom 是 ScopeChannels 的同义写法（同一档：自定义包含并集）。历史/前端配置
	// 可能这样写，读时按 channels 处理，规范值仍是 ScopeChannels。
	scopeCustom = "custom"
)

var ErrInvalidConfig = errors.New("invalid request audit configuration")

type Rule struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Enabled      bool     `json:"enabled"`
	Instructions string   `json:"instructions"`
	Action       string   `json:"action"`    // block | warn
	Threshold    float64  `json:"threshold"` // 命中概率达到该值即触发；默认 0.8
	// Literals 本地字面词条（next-1130 第 3 笔，可缺省）：规则写法二选一——
	// 填了词条的规则先在本地阶段做字面匹配（子串、不区分大小写），命中即按
	// action 触发，不等决策模型；instructions 非空的规则仍送决策模型解释。
	// 两者都填 = 本地先筛一遍、决策模型再评一遍；都空 = 坏规则（ParseConfig 拒）。
	// 只识别明确定义的字面词，绝不做正则/语义猜测，也禁止把已有自然语言规则
	// 暗中改成关键词（用户拍板）。
	Literals []string `json:"literals,omitempty"`
}

func (r *Rule) UnmarshalJSON(raw []byte) error {
	type plain Rule
	value := plain{Enabled: true, Action: ActionBlock, Threshold: 0.8}
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	*r = Rule(value)
	return nil
}

const (
	// DefaultTextRetentionDays 拦截记录原文（sample_text）默认保留 30 天：过了只清原文、
	// 行和元数据（结论/命中规则/分数/tokens）继续留着。
	DefaultTextRetentionDays = 30
	// DefaultRowRetentionDays 拦截记录整行默认保留 180 天：到点连元数据一起删。
	DefaultRowRetentionDays = 180

	// MaxRetentionDays 是保留天数能表示的**上限**：清理按 time.Duration 算，天数 × 24h
	// 超过 int64 纳秒上限（约 292 年）就会溢出成负数，purge 会把负数当成「不动」而静默
	// 停清（报告低-1）。上限取 floor(time.Duration 上限 / 24h) = 106751 天。
	MaxRetentionDays = int(time.Duration(1<<63-1) / (24 * time.Hour))
)

// OpenAI 审查方法的官方类别（omni-moderation 系列返回的 category 键）。
// 显式阈值只接受这些键：写错的键多半是手滑，静默收下会让管理员以为
// 阈值生效了其实永远不匹配。
var OpenAICategories = []string{
	"harassment", "harassment/threatening",
	"hate", "hate/threatening",
	"illicit", "illicit/violent",
	"self-harm", "self-harm/instructions", "self-harm/intent",
	"sexual", "sexual/minors",
	"violence", "violence/graphic",
}

// OpenAIConfig 是 OpenAI 审查方法块（next-1130 第 3 笔，用户两条改动之一）：
// 不用独立凭据——复用现有渠道（ChannelID）与其 key 调 /v1/moderations，
// 渠道与模型都必选、无留空默认。整个块可缺省：没有这块 = 此方法关闭。
type OpenAIConfig struct {
	ChannelID int    `json:"channel_id"` // 必选：调 /v1/moderations 走的渠道（用该渠道 key）
	Model     string `json:"model"`      // 必选：如 omni-moderation-latest，无默认兜底
	// CategoryThresholds 按类别阈值（可缺省）：显式写了的类别用 score >= threshold
	// 判定；没写的类别用 API 返回的类别标记（categories.xxx bool）。键只认
	// OpenAICategories 里的官方类别，值 ∈ (0,1]。
	CategoryThresholds map[string]float64 `json:"category_thresholds,omitempty"`
}

// PlanChannelTarget 是一条「请求方案 + 业务渠道」范围目标：方案是这次请求**落在哪一档**
// （不是路由成员表、不是渠道清单），所以方案 + 渠道必须双正数；单看渠道区分不了
// 「VIP 的 7 号渠道」和「SVIP 的 7 号渠道」，这一对才够。
type PlanChannelTarget struct {
	PlanID    int `json:"plan_id"`
	ChannelID int `json:"channel_id"`
}

type Config struct {
	Enabled bool `json:"enabled"`
	// Scope 审查范围：off / global / channels（custom 是 channels 的同义写法）。空值
	// （旧配置）按 off 读：换范围必须是管理员显式选择，不能让升级把旧配置的规则直接
	// 放大到全站。
	Scope string `json:"scope,omitempty"`
	// ChannelIDs 范围=channels 时的「包含」来源之一：要审的业务渠道 ID（去重、只留 >0）。
	// 业务渠道 ID 只决定「要不要审」，所以它不进指纹缓存键（见 fingerprint 的说明）。
	ChannelIDs []int `json:"channel_ids,omitempty"`
	// PlanIDs 「包含」来源之二（Track 4）：这次请求**已解析的访问方案** ID —— 请求方案，
	// 不是路由成员清单（成员表是方案自己的事，这里只看请求落在哪一档）。
	PlanIDs []int `json:"plan_ids,omitempty"`
	// PlanChannels 「包含」来源之三：只审这一档里的这一个渠道（pair 双正数才算）。
	PlanChannels []PlanChannelTarget `json:"plan_channels,omitempty"`
	// ExcludePlanIDs / ExcludeChannelIDs / ExcludePlanChannels 负规则：任何档位（含
	// global）都先扣掉——整方案、整渠道、方案内的单渠道。包含与排除同时命中时排除优先。
	ExcludePlanIDs      []int               `json:"exclude_plan_ids,omitempty"`
	ExcludeChannelIDs   []int               `json:"exclude_channel_ids,omitempty"`
	ExcludePlanChannels []PlanChannelTarget `json:"exclude_plan_channels,omitempty"`
	ChannelID           int                 `json:"channel_id"` // 审查走的上游渠道（决策模型渠道，如生产 68）；0=未配置
	// Model 决策模型（next-1129 第 5 件）：必选，无默认兜底；空=未选齐，
	// relay 层报错并按「未审查」处理（见 upstream.go）。只影响 decisions 请求体的 model。
	Model string `json:"model,omitempty"`
	// TextRetentionDays / RowRetentionDays 拦截记录保留策略（next-1129b 第 4 件，方案 A）：
	// 原文留多少天、整行留多少天。可选、不强制校验——0/缺省 = 默认 30/180（负值同样按
	// 缺省处理，超过 MaxRetentionDays 按上限算，见下面两个取值方法）。保留天数填错最多是
	// 早清/晚清，不该让整份审查配置存不进去，所以不进 ParseConfig 的校验分支。
	TextRetentionDays int    `json:"text_retention_days,omitempty"`
	RowRetentionDays  int    `json:"row_retention_days,omitempty"`
	Rules             []Rule `json:"rules"`
	// OpenAI OpenAI 审查方法块（可缺省）：渠道+模型必选，顺序在本地规则之后、
	// 决策模型之前（本地规则 → OpenAI → 决策模型）。
	OpenAI *OpenAIConfig `json:"openai,omitempty"`
}

// SampleTextRetentionDays 生效的原文保留天数：0/缺省/负值都用默认 30 天；
// 超过 MaxRetentionDays（天数乘 24h 会溢出）按上限算 —— 宁可按最长可表示天数清，
// 也不能溢出成负数后被当成「不动」而静默停清。
// nil 配置按缺省读，调用方不必先判空（设置读不到的路径就是 nil）。
func (c *Config) SampleTextRetentionDays() int {
	if c == nil || c.TextRetentionDays <= 0 {
		return DefaultTextRetentionDays
	}
	return clampRetentionDays(c.TextRetentionDays)
}

// RecordRowRetentionDays 生效的整行保留天数：0/缺省/负值都用默认 180 天。
func (c *Config) RecordRowRetentionDays() int {
	if c == nil || c.RowRetentionDays <= 0 {
		return DefaultRowRetentionDays
	}
	return clampRetentionDays(c.RowRetentionDays)
}

// clampRetentionDays 把天数卡到可表示范围（见 MaxRetentionDays）。
func clampRetentionDays(days int) int {
	if days > MaxRetentionDays {
		return MaxRetentionDays
	}
	return days
}

// ReasonConfigIncomplete 是「配置不完整·未审」的记录原因常量：记录 reason、日聚合
// config_incomplete 桶、前端标签三处共用同一个字面值。
const ReasonConfigIncomplete = "config_incomplete"

// Incomplete 报告「已启用但一种审查方法都没选齐」——旧版允许「启用+模型留空」走默认
// 模型，升级后解析照常容忍、运行时每笔记 unaudited/config_incomplete，保存仍拒。
// 判据与保存校验同口径：决策模型渠道+模型，或 OpenAI 方法块，至少其一选齐才算完整。
func (c *Config) Incomplete() bool {
	if c == nil || !c.Enabled {
		return false
	}
	decisionsReady := c.ChannelID > 0 && strings.TrimSpace(c.Model) != ""
	return !decisionsReady && c.OpenAI == nil
}

// ParseConfig 解析并校验设置值。校验口径照 gpt-load audit.go validate：
// 规则 id 唯一非空、instructions 非空、action ∈ {block,warn}、threshold ∈ (0,1]。
func ParseConfig(raw string) (*Config, error) {
	cfg := &Config{}
	if strings.TrimSpace(raw) == "" {
		return cfg, nil
	}
	if err := json.Unmarshal([]byte(raw), cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	// 决策模型可选：只去空白，空串留给 relay 层补默认值，不在此处校验必填。
	cfg.Model = strings.TrimSpace(cfg.Model)
	// 范围只认这几种：空串（旧配置）= off；写错的值直接报错，别在运行时猜。
	cfg.Scope = strings.ToLower(strings.TrimSpace(cfg.Scope))
	switch cfg.Scope {
	case "", ScopeOff, ScopeGlobal, ScopeChannels:
	case scopeCustom:
		// channels 的同义写法：落成规范值，让 AuditScope/保存侧只有一个真值。
		cfg.Scope = ScopeChannels
	default:
		return nil, fmt.Errorf("%w: scope must be off, global or channels", ErrInvalidConfig)
	}
	// 范围字段只做规范化（去重、只留正数、pair 双正）：读侧对历史/脏数据安全容忍，
	// 非法值只会被丢掉（= 少审），绝不放宽成「审更多」。保存侧另行拒收（见
	// model.ValidateRequestAuditConfig）。
	cfg.ChannelIDs = normalizeChannelIDs(cfg.ChannelIDs)
	cfg.PlanIDs = normalizePlanIDs(cfg.PlanIDs)
	cfg.PlanChannels = normalizePlanChannels(cfg.PlanChannels)
	cfg.ExcludePlanIDs = normalizePlanIDs(cfg.ExcludePlanIDs)
	cfg.ExcludeChannelIDs = normalizeChannelIDs(cfg.ExcludeChannelIDs)
	cfg.ExcludePlanChannels = normalizePlanChannels(cfg.ExcludePlanChannels)
	// OpenAI 方法块：存在即要求渠道+模型都选齐（用户 11-28 改动①：无留空默认、
	// 无独立凭据）；类别阈值的键只认官方类别、值 ∈ (0,1]。
	if cfg.OpenAI != nil {
		if cfg.OpenAI.ChannelID <= 0 {
			return nil, fmt.Errorf("%w: openai audit channel is required", ErrInvalidConfig)
		}
		if strings.TrimSpace(cfg.OpenAI.Model) == "" {
			return nil, fmt.Errorf("%w: openai audit model is required", ErrInvalidConfig)
		}
		cfg.OpenAI.Model = strings.TrimSpace(cfg.OpenAI.Model)
		for category, threshold := range cfg.OpenAI.CategoryThresholds {
			if !isOpenAICategory(category) {
				return nil, fmt.Errorf("%w: unknown openai moderation category %q", ErrInvalidConfig, category)
			}
			if threshold <= 0 || threshold > 1 {
				return nil, fmt.Errorf("%w: openai category %q threshold must be in (0,1]", ErrInvalidConfig, category)
			}
		}
	}
	// 启用未选齐**不在解析时拒**（用户 11-29 升级裁定）：旧版允许「启用+模型留空」走
	// 默认模型，升级后旧配置照常加载、审查链逐笔记「配置不完整·未审」；保存侧仍严
	// （见 model.ValidateRequestAuditConfig），新增/编辑必须选齐至少一种方法。
	seen := map[string]bool{}
	for i := range cfg.Rules {
		r := &cfg.Rules[i]
		r.ID = strings.TrimSpace(r.ID)
		if r.ID == "" {
			return nil, fmt.Errorf("%w: rule %d has empty id", ErrInvalidConfig, i)
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("%w: duplicate rule id %q", ErrInvalidConfig, r.ID)
		}
		seen[r.ID] = true
		// 两种写法至少一种：自然语言 instructions（送决策模型）或字面词条
		// literals（本地阶段）。词条逐条去空白、弃空串；全空等于没写。
		if strings.TrimSpace(r.Instructions) == "" && len(r.Literals) == 0 {
			return nil, fmt.Errorf("%w: rule %q needs instructions or literals", ErrInvalidConfig, r.ID)
		}
		if len(r.Literals) > 0 {
			cleaned := make([]string, 0, len(r.Literals))
			for _, literal := range r.Literals {
				if t := strings.TrimSpace(literal); t != "" {
					cleaned = append(cleaned, t)
				}
			}
			r.Literals = cleaned
			if len(r.Literals) == 0 && strings.TrimSpace(r.Instructions) == "" {
				return nil, fmt.Errorf("%w: rule %q needs instructions or literals", ErrInvalidConfig, r.ID)
			}
		}
		if r.Action != ActionBlock && r.Action != ActionWarn {
			return nil, fmt.Errorf("%w: rule %q action must be block or warn", ErrInvalidConfig, r.ID)
		}
		if r.Threshold <= 0 || r.Threshold > 1 {
			return nil, fmt.Errorf("%w: rule %q threshold must be in (0,1]", ErrInvalidConfig, r.ID)
		}
	}
	return cfg, nil
}

// isOpenAICategory 报告键是不是官方审查类别。
func isOpenAICategory(category string) bool {
	for _, known := range OpenAICategories {
		if category == known {
			return true
		}
	}
	return false
}

// normalizeChannelIDs 去重、去零、去负，保持提交顺序（指纹/日志里读起来和人选的一致）。
// 数量不设硬上限：渠道 ID 是管理员自己选的，多选了只是多审几类流量，不该因此存不进设置。
func normalizeChannelIDs(ids []int) []int {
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

// normalizePlanIDs 与 normalizeChannelIDs 同口径：方案 ID 也去重、只留 >0、保持顺序。
func normalizePlanIDs(ids []int) []int {
	return normalizeChannelIDs(ids)
}

// normalizePlanChannels 去重、丢弃不合法 pair（方案或渠道不是正数），保持提交顺序。
// pair 必须**双正**：只写一半的目标在语义上不成立，读侧直接丢掉（少审，不多审）。
func normalizePlanChannels(pairs []PlanChannelTarget) []PlanChannelTarget {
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

// AuditScope 归一化后的审查范围：未知值一律按 off 读（脏数据只可能少审，不可能多审）。
// nil 配置按 off 读，调用方不必先判空。
func (c *Config) AuditScope() string {
	if c == nil {
		return ScopeOff
	}
	switch strings.ToLower(strings.TrimSpace(c.Scope)) {
	case ScopeGlobal:
		return ScopeGlobal
	case ScopeChannels, scopeCustom:
		// 指定范围但一条都没选（渠道 / 方案 / 方案内渠道全空）：等于没选范围，按关闭
		// 处理（不猜、不放行全站）。custom 是 channels 的同义写法。
		if !c.hasIncludeTargets() {
			return ScopeOff
		}
		return ScopeChannels
	default:
		return ScopeOff
	}
}

// hasIncludeTargets 报告「包含」侧是否还有任何有效目标：渠道/方案 ID 必须 >0，pair 必须
// 双正。直接扫描原始切片，不建 map/不分配：范围是热路（每个候选渠道一次），归一化只在
// ParseConfig 做一次（去重/只留正数），所以这里只需要「有没有」，脏值当没选。
func (c *Config) hasIncludeTargets() bool {
	for _, id := range c.ChannelIDs {
		if id > 0 {
			return true
		}
	}
	for _, id := range c.PlanIDs {
		if id > 0 {
			return true
		}
	}
	for _, pair := range c.PlanChannels {
		if pair.PlanID > 0 && pair.ChannelID > 0 {
			return true
		}
	}
	return false
}

// AuditsTarget 报告「请求方案 planID 下的业务渠道 channelID」要不要审 —— 发包前的唯一判据。
// planID 是这次请求**已经解析过**的访问方案（0 = 无方案），channelID 是当前候选渠道。
//
// 判定顺序（负规则永远先扣，global 也不例外）：
//  1. 总开关关 / 范围 off → 不审；
//  2. 负规则：整方案（exclude_plan_ids）、整渠道（exclude_channel_ids）、方案内的这个
//     渠道（exclude_plan_channels，只有双正数才比）任一命中 → 不审；
//  3. global → 审；
//  4. channels/custom → channel_ids ∪ plan_ids ∪ plan_channels 命中才审；
//  5. 其余一律不审（未知/脏值不放宽）。
//
// 热路：入参已判正（planID/channelID 为 0 或负时相应维度直接不参与），所以直接扫原始切片
// 比相等即可（不建索引/不缓存/不去重）——去重与去脏值已由 ParseConfig 一次性做完。
func (c *Config) AuditsTarget(planID, channelID int) bool {
	if c == nil || !c.Enabled {
		return false
	}
	scope := c.AuditScope()
	if scope == ScopeOff {
		return false
	}
	// 负规则先扣：整方案、整渠道、方案内这个渠道。
	if planID > 0 && containsID(c.ExcludePlanIDs, planID) {
		return false
	}
	if channelID > 0 && containsID(c.ExcludeChannelIDs, channelID) {
		return false
	}
	if planID > 0 && channelID > 0 && containsPlanChannel(c.ExcludePlanChannels, planID, channelID) {
		return false
	}
	if scope == ScopeGlobal {
		return true
	}
	// channels / custom：三种「包含」来源取并集，命中任一即审。
	if channelID > 0 && containsID(c.ChannelIDs, channelID) {
		return true
	}
	if planID > 0 && containsID(c.PlanIDs, planID) {
		return true
	}
	return planID > 0 && channelID > 0 && containsPlanChannel(c.PlanChannels, planID, channelID)
}

// AuditsChannel 是 AuditsTarget 的渠道维旧口径：只看渠道，方案按 0（无方案）读。
// 保留它给「手里没有方案」的既有调用方与测试，语义与改造前逐字一致。
func (c *Config) AuditsChannel(channelID int) bool {
	return c.AuditsTarget(0, channelID)
}

// containsID 报告 id 是否在列表里：原值直比即可（ParseConfig 已归一，脏值永远不等于正 id）。
func containsID(ids []int, id int) bool {
	for _, value := range ids {
		if value == id {
			return true
		}
	}
	return false
}

// containsPlanChannel 报告（planID, channelID）这一对是否在 pair 列表里（原值直比，双正才比）。
func containsPlanChannel(pairs []PlanChannelTarget, planID, channelID int) bool {
	for _, pair := range pairs {
		if pair.PlanID == planID && pair.ChannelID == channelID {
			return true
		}
	}
	return false
}
