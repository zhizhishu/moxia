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

	"github.com/zhizhishu/moxia/internal/policyscope"
)

// 审查范围三档（next-1129b 第 6 件）：哪一类业务渠道要审，与「决策模型渠道」
// （Config.ChannelID，问谁判）是两件事，别混。真值在 policyscope，这里只留导出别名，
// 既有调用方（relay 的 gate、测试）一个字都不用改。
const (
	// ScopeOff 关闭：不审查。旧配置没有 scope 字段时也按这一档处理——原先只有少数
	// api key 开了审查，直接把那批规则当成全站规则会把影响面放大到所有流量。
	ScopeOff = policyscope.ScopeOff
	// ScopeGlobal 全局：所有业务转发渠道都审（聊天/图片/raw/视频/MJ/异步等独立入口）。
	ScopeGlobal = policyscope.ScopeGlobal
	// ScopeChannels 指定范围：三种「包含」来源（channel_ids / plan_ids / plan_channels）
	// 取并集，命中才审；custom 是它的同义写法（见 policyscope.NormalizeScopeMode）。
	ScopeChannels = policyscope.ScopeChannels
)

var ErrInvalidConfig = errors.New("invalid request audit configuration")

type Rule struct {
	AlwaysReview bool    `json:"always_review,omitempty"`
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Enabled      bool    `json:"enabled"`
	Instructions string  `json:"instructions"`
	Action       string  `json:"action"`    // block | warn
	Threshold    float64 `json:"threshold"` // 命中概率达到该值即触发；默认 0.8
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
	Mode      string    `json:"mode,omitempty"`
	Gray      *GrayZone `json:"gray,omitempty"`
	ChannelID int       `json:"channel_id"` // 必选：调 /v1/moderations 走的渠道（用该渠道 key）
	Model     string    `json:"model"`      // 必选：如 omni-moderation-latest，无默认兜底
	// CategoryThresholds 按类别阈值（可缺省）：显式写了的类别用 score >= threshold
	// 判定；没写的类别用 API 返回的类别标记（categories.xxx bool）。键只认
	// OpenAICategories 里的官方类别，值 ∈ (0,1]。
	CategoryThresholds map[string]float64 `json:"category_thresholds,omitempty"`
}

// PlanChannelTarget 是一条「请求方案 + 业务渠道」范围目标：方案是这次请求**落在哪一档**
// （不是路由成员表、不是渠道清单），所以方案 + 渠道必须双正数；单看渠道区分不了
// 「VIP 的 7 号渠道」和「SVIP 的 7 号渠道」，这一对才够。类型别名指向 policyscope，
// 所以既有调用方/测试（requestaudit.PlanChannelTarget{...}）写法不变。
type PlanChannelTarget = policyscope.PlanChannelTarget

type Config struct {
	localMatcher    *localMatcher
	Local           StageConfig    `json:"local,omitempty"`
	Decision        DecisionConfig `json:"decision,omitempty"`
	DecisionTimeout time.Duration  `json:"-"`
	Enabled         bool           `json:"enabled"`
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
	// BlockResponseMode / BlockMessage 请求前拦截时回给客户端的方式与文案（见 block_response.go）：
	// 空值 = 友好拒绝 + 默认文案；写错的值在解析时拒绝。
	BlockResponseMode string `json:"block_response_mode,omitempty"`
	BlockMessage      string `json:"block_message,omitempty"`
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
	// ReplyGuard 生成中途实时刹停（方案 B1，见 reply_guard.go）：nil / enabled=false 即关闭。
	ReplyGuard *ReplyGuardConfig `json:"reply_guard,omitempty"`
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
	return parseConfig(raw, false)
}

// ParseRuntimeConfig 容忍已持久化的单条坏输出规则，不放宽保存校验。
func ParseRuntimeConfig(raw string) (*Config, error) {
	return parseConfig(raw, true)
}

func parseConfig(raw string, runtime bool) (*Config, error) {
	cfg := &Config{}
	if strings.TrimSpace(raw) == "" {
		return cfg, nil
	}
	if err := json.Unmarshal([]byte(raw), cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	// 决策模型可选：只去空白，空串留给 relay 层补默认值，不在此处校验必填。
	cfg.Model = strings.TrimSpace(cfg.Model)
	if err := cfg.normalizeModes(); err != nil {
		return nil, err
	}
	if err := cfg.normalizeBlockResponse(); err != nil {
		return nil, err
	}
	// 范围只认这几种：空串（旧配置）= off；custom 落成 channels 这个规范值，让
	// AuditScope/保存侧只有一个真值；写错的值直接报错，别在运行时猜。
	scopeMode, modeOK := policyscope.NormalizeScopeMode(cfg.Scope)
	if !modeOK {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, policyscope.ErrInvalidScope)
	}
	cfg.Scope = scopeMode
	// 范围字段只做规范化（去重、只留正数、pair 双正）：读侧对历史/脏数据安全容忍，
	// 非法值只会被丢掉（= 少审），绝不放宽成「审更多」。保存侧另行拒收（见
	// model.ValidateRequestAuditConfig）。
	cfg.ChannelIDs = policyscope.NormalizeIDs(cfg.ChannelIDs)
	cfg.PlanIDs = policyscope.NormalizeIDs(cfg.PlanIDs)
	cfg.PlanChannels = policyscope.NormalizePlanChannels(cfg.PlanChannels)
	cfg.ExcludePlanIDs = policyscope.NormalizeIDs(cfg.ExcludePlanIDs)
	cfg.ExcludeChannelIDs = policyscope.NormalizeIDs(cfg.ExcludeChannelIDs)
	cfg.ExcludePlanChannels = policyscope.NormalizePlanChannels(cfg.ExcludePlanChannels)
	// OpenAI 方法块：存在即要求渠道+模型都选齐（用户 11-28 改动①：无留空默认、
	// 无独立凭据）；类别阈值的键只认官方类别、值 ∈ (0,1]。
	if cfg.OpenAI != nil && cfg.OpenAI.Mode != ModeOff {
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
	if err := prepareReplyGuard(cfg.ReplyGuard, runtime); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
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

// policyScope 把 Config 的范围字段按值装进 policyscope.Scope：只拷切片头，不复制底层
// 数组（范围是热路，每个候选渠道都调一次，不许因此分配）。调用方已判过 c != nil。
func (c *Config) policyScope() policyscope.Scope {
	return policyscope.Scope{
		Scope:               c.Scope,
		PlanIDs:             c.PlanIDs,
		ChannelIDs:          c.ChannelIDs,
		PlanChannels:        c.PlanChannels,
		ExcludePlanIDs:      c.ExcludePlanIDs,
		ExcludeChannelIDs:   c.ExcludeChannelIDs,
		ExcludePlanChannels: c.ExcludePlanChannels,
	}
}

// AuditScope 归一化后的审查范围：未知值一律按 off 读（脏数据只可能少审，不可能多审）。
// nil 配置按 off 读，调用方不必先判空。判定真值在 policyscope.Scope.EffectiveMode：
// channels/custom 但三种包含来源全空 = off（显式选了范围却什么都没选，不能读成全站）。
func (c *Config) AuditScope() string {
	if c == nil {
		return ScopeOff
	}
	scope := c.policyScope()
	return scope.EffectiveMode()
}

// AuditsTarget 报告「请求方案 planID 下的业务渠道 channelID」要不要审 —— 发包前的唯一判据。
// planID 是这次请求**已经解析过**的访问方案（0 = 无方案），channelID 是当前候选渠道。
//
// 判定顺序：总开关关 / 范围 off → 不审；负规则（整方案、整渠道、方案内的这个渠道，
// global 也不例外）任一命中 → 不审；global → 审；channels/custom → channel_ids ∪
// plan_ids ∪ plan_channels 命中才审。完整语义（与脱敏范围共用同一份代码）在
// policyscope.Scope.Allows，改口径只改那一处。
//
// 热路：入参已判正（planID/channelID 为 0 或负时相应维度直接不参与），policyscope 侧
// 直接扫原始切片比相等（不建索引/不缓存/不去重）——去重与去脏值已由 ParseConfig 做完。
func (c *Config) AuditsTarget(planID, channelID int) bool {
	return c != nil && c.Enabled && c.ScopeAllows(planID, channelID)
}

// ScopeAllows 只判范围与排除项；独立启用的回复拦截也服从相同范围。
func (c *Config) ScopeAllows(planID, channelID int) bool {
	if c == nil {
		return false
	}
	scope := c.policyScope()
	return scope.Allows(planID, channelID)
}

// AuditsChannel 是 AuditsTarget 的渠道维旧口径：只看渠道，方案按 0（无方案）读。
// 保留它给「手里没有方案」的既有调用方与测试，语义与改造前逐字一致。
func (c *Config) AuditsChannel(channelID int) bool {
	return c.AuditsTarget(0, channelID)
}
