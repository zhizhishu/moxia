// Package requestaudit 发上游前的决策模型风控审查（feat/request-audit）。
// 照抄 gpt-load internal/requestaudit（audit.go / review.go / content.go）的形状：
//   - 配置形状（enabled + scope/scope 渠道列表 + rules[{id,name,enabled,instructions,action,threshold}]，
//     默认 action=block、threshold=0.8）照 audit.go Rule/Config；
//   - sha256 指纹缓存 1 小时、不存原文，照 review.go hashParts + evidence cache；
//     键 = 取样 + 每条启用规则的 id/instructions/action/threshold + 决策模型 + 决策模型渠道
//     （next-1129b 第 3 件：原先只有规则 id，改文本/改模型也会命中旧结论；第 6 件补决策渠道）；
//   - 24KB 取样、2 秒超时、fail-open（失败放行并标「未审查」）照 decisions-api-1128.md §4。
//
// 与 gpt-load 的差异：取样不做头中尾三段摘录，按工单直接取请求正文前 24KB；
// 审查调用走 octopus 自己的渠道闸门/RPM（见 upstream.go），不走 gpt-load 的 group 体系。
package requestaudit

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

const SettingKey = "request_audit"

// MaxSampleBytes 审计取样上限：请求正文前 24KB（工单口径；gpt-load audit.go
// MaxRequestBytes 同为 24<<10，为其 JEV 32k token 上下文的保守预算）。
const MaxSampleBytes = 24 << 10

const (
	ActionBlock = "block"
	ActionWarn  = "warn"
)

// 审查范围三档（next-1129b 第 6 件）：哪一类业务渠道要审，与「决策模型渠道」
// （Config.ChannelID，问谁判）是两件事，别混。
const (
	// ScopeOff 关闭：不审查。旧配置没有 scope 字段时也按这一档处理——原先只有少数
	// api key 开了审查，直接把那批规则当成全站规则会把影响面放大到所有流量。
	ScopeOff = "off"
	// ScopeGlobal 全局：所有业务转发渠道都审（聊天/图片/raw/视频/MJ/异步等独立入口）。
	ScopeGlobal = "global"
	// ScopeChannels 指定渠道：只审 ChannelIDs 里列出的业务渠道。
	ScopeChannels = "channels"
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

type Config struct {
	Enabled bool `json:"enabled"`
	// Scope 审查范围：off / global / channels（见上面的常量）。空值（旧配置）按 off 读：
	// 换范围必须是管理员显式选择，不能让升级把旧配置的规则直接放大到全站。
	Scope string `json:"scope,omitempty"`
	// ChannelIDs 范围=channels 时要审的业务渠道 ID（去重、只留 >0）。业务渠道 ID 只决定
	// 「要不要审」，所以它不进指纹缓存键（见 fingerprint 的说明）。
	ChannelIDs []int `json:"channel_ids,omitempty"`
	ChannelID  int   `json:"channel_id"` // 审查走的上游渠道（决策模型渠道，如生产 68）；0=未配置
	// Model 决策模型（next-1129 第 5 件）：可选，不校验必填；空=由 relay 层用默认值
	// （gpt-6-luna，见 relay/request_audit_hook.go）。只影响 decisions 请求体的 model。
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
	// 范围只认三档：空串（旧配置）= off；写错的值直接报错，别在运行时猜。
	cfg.Scope = strings.ToLower(strings.TrimSpace(cfg.Scope))
	switch cfg.Scope {
	case "", ScopeOff, ScopeGlobal, ScopeChannels:
	default:
		return nil, fmt.Errorf("%w: scope must be off, global or channels", ErrInvalidConfig)
	}
	cfg.ChannelIDs = normalizeChannelIDs(cfg.ChannelIDs)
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

// AuditScope 归一化后的审查范围：未知值一律按 off 读（脏数据只可能少审，不可能多审）。
// nil 配置按 off 读，调用方不必先判空。
func (c *Config) AuditScope() string {
	if c == nil {
		return ScopeOff
	}
	switch strings.ToLower(strings.TrimSpace(c.Scope)) {
	case ScopeGlobal:
		return ScopeGlobal
	case ScopeChannels:
		if len(normalizeChannelIDs(c.ChannelIDs)) == 0 {
			// 指定渠道但一条都没选：等于没选范围，按关闭处理（不猜、不放行全站）。
			return ScopeOff
		}
		return ScopeChannels
	default:
		return ScopeOff
	}
}

// AuditsChannel 报告这个业务渠道是否要审查：
//   - 总开关关 / 范围 off → 不审；
//   - global → 全审（不看 ChannelIDs）；
//   - channels → 只在列表里才审。
//
// 这是「要不要审」的唯一判据：relay 每个候选业务渠道在发包前都问它一次。
func (c *Config) AuditsChannel(channelID int) bool {
	if c == nil || !c.Enabled {
		return false
	}
	switch c.AuditScope() {
	case ScopeGlobal:
		return true
	case ScopeChannels:
		for _, id := range c.ChannelIDs {
			if id == channelID {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func (c *Config) activeRules() []Rule {
	var out []Rule
	for _, r := range c.Rules {
		if r.Enabled {
			out = append(out, r)
		}
	}
	return out
}

// Sample 取请求正文前 24KB（工单口径），不足则全量。
func Sample(body []byte) []byte {
	if len(body) <= MaxSampleBytes {
		return body
	}
	return body[:MaxSampleBytes]
}

// fingerprint 照 gpt-load review.go hashParts：长度前缀+分段 sha256，只存哈希不存原文。
//
// next-1129b 第 3 件（SWE-2 中危）：原来只把「取样 + 启用规则 id」喂进哈希，于是改规则
// 文本 / 改 action / 改阈值 / 换决策模型之后，1 小时内的旧概率仍会被命中——命中给出的结论
// 跟当前配置没有关系。现在把真正决定「问什么、问谁」的成分全部纳入：
//   - 取样原文；
//   - 每条启用规则的 id + instructions + action + threshold（按启用顺序，顺序敏感：
//     decisions 的 questions 就是按这个顺序发出去的）；
//   - 决策模型 model（空串也是确定值：relay 层钩子已经把默认模型名填好才调进来，见
//     relay/request_audit_hook.go，所以这里照实进哈希）；
//   - 决策模型渠道 ID（Config.ChannelID）：换渠道等于换了一个上游裁判，同一份取样问不同
//     上游没有理由复用概率（next-1129b 第 6 件补的漏项：指纹原先只看 model 名字）。
//
// 业务渠道 ID 刻意**不**进哈希：它只决定「要不要审」，不影响「审出来的概率」。所以同一
// 请求换渠道、甚至跨请求换渠道，只要取样/规则/阈值/模型/决策渠道一致就命中同一条缓存。
func fingerprint(sample []byte, rules []Rule, model string, decisionChannelID int) [32]byte {
	h := sha256.New()
	var length [8]byte
	writePart := func(part []byte) {
		binary.LittleEndian.PutUint64(length[:], uint64(len(part)))
		h.Write(length[:])
		h.Write(part)
	}
	writePart(sample)
	writePart([]byte(model))
	var decisionChannel [8]byte
	binary.LittleEndian.PutUint64(decisionChannel[:], uint64(uint32(decisionChannelID)))
	writePart(decisionChannel[:])
	for _, r := range rules {
		writePart([]byte(r.ID))
		writePart([]byte(r.Instructions))
		writePart([]byte(strings.Join(r.Literals, "\x1f")))
		writePart([]byte(r.Action))
		// 阈值按 IEEE-754 位串入哈希：不受浮点转字符串的格式差异影响。
		var threshold [8]byte
		binary.LittleEndian.PutUint64(threshold[:], math.Float64bits(r.Threshold))
		writePart(threshold[:])
	}
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return digest
}

const cacheTTL = time.Hour

type fingerprintCache struct {
	mu      sync.Mutex
	entries map[[32]byte]cacheEntry
	order   [][32]byte // 简单 FIFO 驱逐，上限 4096 条防内存膨胀
}

type cacheEntry struct {
	verdicts map[string]float64 // ruleID -> probability
	expires  time.Time
}

const cacheMaxEntries = 4096

func newFingerprintCache() *fingerprintCache {
	return &fingerprintCache{entries: map[[32]byte]cacheEntry{}}
}

func (c *fingerprintCache) get(key [32]byte, now time.Time) (map[string]float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || now.After(entry.expires) {
		return nil, false
	}
	out := make(map[string]float64, len(entry.verdicts))
	for k, v := range entry.verdicts {
		out[k] = v
	}
	return out, true
}

func (c *fingerprintCache) put(key [32]byte, verdicts map[string]float64, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok {
		c.order = append(c.order, key)
		for len(c.order) > cacheMaxEntries {
			victim := c.order[0]
			c.order = c.order[1:]
			delete(c.entries, victim)
		}
	}
	cp := make(map[string]float64, len(verdicts))
	for k, v := range verdicts {
		cp[k] = v
	}
	c.entries[key] = cacheEntry{verdicts: cp, expires: now.Add(cacheTTL)}
}

type Finding struct {
	// Method 标记这条命中来自哪个方法（local/openai/decisions）：记账按方法分列，
	// 不能再让 local 与 decisions 共用全部非 openai 命中（Fusion 16:20 中-6）。
	Method string `json:"method,omitempty"`
	RuleID      string  `json:"rule_id"`
	Name        string  `json:"name"`
	Action      string  `json:"action"`
	Probability float64 `json:"probability"`
}

// 审查方法标识（执行顺序即此顺序：本地规则 → OpenAI → 决策模型，用户拍板）。
const (
	MethodLocal     = "local"
	MethodOpenAI    = "openai"
	MethodDecisions = "decisions"
)

// MethodOutcome 一个方法的执行明细：短路未跑的方法不出现在列表里
// （「短路没有调用数」）；跑了但失败的方法 Audited=false 并带 Reason
// （「此方法未审」），不阻断后续方法。
type MethodOutcome struct {
	Method      string   `json:"method"`
	Audited     bool     `json:"audited"`
	Called      bool     `json:"called"` // 真打了上游（local 恒 false；openai 429/超时也 true）
	InputTokens int64    `json:"input_tokens,omitempty"` // 决策模型实际派送的采样估算
	Blocked     bool     `json:"blocked"`
	DurationMs  int64    `json:"duration_ms"`
	Categories  []string `json:"categories,omitempty"` // openai 命中类别
	// Uncovered 记录未送审内容的原因，以及显式阈值但上游未回分数的类别。
	Uncovered []string `json:"uncovered,omitempty"`
	Model     string   `json:"model,omitempty"`      // 本方法实际用的模型（记账用真值）
	ChannelID int      `json:"channel_id,omitempty"` // 本方法实际走的渠道（记账按它存，Fusion 中-6）
	Reason    string   `json:"reason,omitempty"`
}

type Outcome struct {
	Audited  bool      `json:"audited"` // false=未审查（fail-open 放行）：所有该跑的方法全未审
	Blocked  bool      `json:"blocked"`
	CacheHit bool      `json:"cache_hit"`
	Findings []Finding `json:"findings,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	// Methods 逐方法明细（next-1130 第 3 笔）：记账/页面按它拆方法行，
	// 空 = 旧口径单一决策方法（兼容路径不会出现——新实现总是填）。
	Methods []MethodOutcome `json:"methods,omitempty"`
}

// DecisionsCaller 生产实现见 upstream.go（走渠道闸门/RPM/2 秒超时）；
// 测试注入 mock，绝不发真实请求。
type DecisionsCaller func(ctx context.Context, sc SampleContext, questions []Question) (map[string]float64, bool, error)

// SampleContext 导出以便 relay 层与测试注入 caller。
type SampleContext struct {
	ChannelID int
	Sample    []byte
	Model     string
}

type Question struct {
	RuleID string
	Query  string
}

// buildInput 组装 decisions 的 input：管理员自然语言 instructions 包进问题，
// 请求样本原文放入。问题用 predicate 题型（概率），照 decisions-api-1128.md §1。
func buildQuestions(rules []Rule) []Question {
	out := make([]Question, 0, len(rules))
	for _, r := range rules {
		out = append(out, Question{RuleID: r.ID, Query: strings.TrimSpace(r.Instructions)})
	}
	return out
}

type Auditor struct {
	caller     DecisionsCaller
	moderation OpenAIModerationCaller
	cache      *fingerprintCache
	now        func() time.Time
}

func NewAuditor(caller DecisionsCaller, moderation OpenAIModerationCaller) *Auditor {
	return &Auditor{caller: caller, moderation: moderation, cache: newFingerprintCache(), now: time.Now}
}

// matchLiterals 本地字面匹配：子串、不区分大小写（中文无大小写、英文用户预期
// 不敏感）。只识别明确定义的词条，不做正则/语义猜测。返回命中的词条。
func matchLiterals(sample string, literals []string) []string {
	lowered := strings.ToLower(sample)
	hits := make([]string, 0, 1)
	for _, literal := range literals {
		if literal == "" {
			continue
		}
		if strings.Contains(lowered, strings.ToLower(literal)) {
			hits = append(hits, literal)
		}
	}
	return hits
}

// RequestInput carries a full body, a raw sample, or an uncovered reason.
type RequestInput struct {
	Body               []byte
	MultipartBoundary  string
	MultipartAudioFile bool // The multipart form's file field is audio by endpoint contract.
	Uncovered          string
	// SampleOnly means Body is usable by the raw sample methods, but not by OpenAI.
	// It must be accompanied by an Uncovered reason.
	SampleOnly bool
}

// Audit audits a JSON request body.
func (a *Auditor) Audit(ctx context.Context, cfg *Config, channelID int, model string, body []byte) Outcome {
	return a.AuditRequest(ctx, cfg, channelID, model, RequestInput{Body: body})
}

// AuditRequest 按「本地规则 → OpenAI → 决策模型」顺序执行（next-1130 第 3 笔，用户拍板）。
// 任一方法明确阻断立即短路（后续方法不跑、没有调用数）；告警继续。某方法超时/
// 429/不可解析只记该方法「未审」并继续后续方法；全部该跑的方法都未审才整体
// fail-open（Audited=false 放行）。channelID/model 是决策方法的渠道与模型
// （OpenAI 方法的渠道/模型在 cfg.OpenAI 里）。
func (a *Auditor) AuditRequest(ctx context.Context, cfg *Config, channelID int, model string, input RequestInput) Outcome {
	if cfg == nil || !cfg.Enabled {
		return Outcome{Audited: true}
	}
	rules := cfg.activeRules()
	sample := Sample(input.Body)
	sampleUnavailable := input.Uncovered != "" && !input.SampleOnly
	out := Outcome{Audited: true}
	anyAudited := false
	unauditedReasons := make([]string, 0, 2)

	// ── 阶段 1：本地字面规则（零上游、零调用数）──
	localRules := make([]Rule, 0, len(rules))
	for _, r := range rules {
		if len(r.Literals) > 0 {
			localRules = append(localRules, r)
		}
	}
	if len(localRules) > 0 {
		started := a.now()
		method := MethodOutcome{Method: MethodLocal, Audited: true, Model: ""}
		if sampleUnavailable {
			method.Audited = false
			method.Uncovered = []string{input.Uncovered}
			method.Reason = "uncovered input: " + input.Uncovered
			unauditedReasons = append(unauditedReasons, "local: "+method.Reason)
		}
		text := string(sample)
		blocked := false
		for _, r := range localRules {
			hits := matchLiterals(text, r.Literals)
			if len(hits) == 0 {
				continue
			}
			// 字面命中是确定事件不是概率：按 1.0 记，阈值恒过。
			out.Findings = append(out.Findings, Finding{Method: MethodLocal, RuleID: r.ID, Name: r.Name, Action: r.Action, Probability: 1.0})
			if r.Action == ActionBlock {
				blocked = true
			}
		}
		method.Blocked = blocked
		method.DurationMs = a.now().Sub(started).Milliseconds()
		out.Methods = append(out.Methods, method)
		anyAudited = method.Audited
		if blocked {
			out.Blocked = true
			return out
		}
	}

	// ── 阶段 2：OpenAI 审查（配置了就跑；无输入/失败只记该方法未审）──
	if cfg.OpenAI != nil {
		started := a.now()
		method := MethodOutcome{Method: MethodOpenAI, Model: cfg.OpenAI.Model, ChannelID: cfg.OpenAI.ChannelID}
		moderationInput := extractModerationInput(input)
		method.Uncovered = moderationInput.Uncovered
		if a.moderation == nil {
			method.Reason = "no moderation caller"
		} else if moderationInput.empty() {
			method.Reason = "no auditable input (uncovered)"
		} else {
			result, called, err := a.moderation(ctx, cfg.OpenAI.ChannelID, cfg.OpenAI.Model, moderationInput)
			method.Called = called
			switch {
			case err != nil:
				method.Reason = err.Error()
			case result == nil:
				method.Reason = "no auditable input (uncovered)"
			case len(result.Categories) == 0 && len(result.CategoryScores) == 0:
				// HTTP 200 但零类别零评分：等于没审（Fusion 16:20 中-4），不得记通过。
				method.Audited = false
				method.Reason = "empty moderation result (uncovered)"
			default:
				method.Audited = true
				hits := evaluateModeration(result.Categories, result.CategoryScores, cfg.OpenAI.CategoryThresholds)
				method.Categories = hits
				// 显式阈值类别但上游没回分数：不能记为该类别通过（Fusion 中-4）——
				// 记进 uncovered 让页面/日志看到「此类未覆盖」。
				var missingScores []string
				for category := range cfg.OpenAI.CategoryThresholds {
					if _, scored := result.CategoryScores[category]; !scored {
						missingScores = append(missingScores, category)
					}
				}
				if len(missingScores) > 0 {
					sort.Strings(missingScores)
					method.Uncovered = append(method.Uncovered, missingScores...)
					prefix := "uncovered categories: "
					if len(missingScores) == len(cfg.OpenAI.CategoryThresholds) {
						method.Audited = false
						prefix = "all configured categories uncovered: "
					}
					method.Reason = prefix + strings.Join(missingScores, ",")
				}
				for _, category := range hits {
					out.Findings = append(out.Findings, Finding{
						Method:      MethodOpenAI,
						RuleID:      "openai:" + category,
						Name:        "OpenAI 审查 · " + category,
						Action:      ActionBlock,
						Probability: result.CategoryScores[category],
					})
				}
				if len(hits) > 0 {
					method.Blocked = true
				}
			}
		}
		if len(moderationInput.Uncovered) > 0 {
			reason := "uncovered input: " + strings.Join(moderationInput.Uncovered, ", ")
			if method.Reason != "" {
				reason = method.Reason + "; " + reason
			}
			method.Reason = reason
		}
		method.DurationMs = a.now().Sub(started).Milliseconds()
		out.Methods = append(out.Methods, method)
		if method.Audited {
			anyAudited = true
		}
		if method.Reason != "" {
			unauditedReasons = append(unauditedReasons, "openai: "+method.Reason)
		}
		if method.Blocked {
			out.Blocked = true
			out.Reason = method.Reason
			return out
		}
	}

	// ── 阶段 3：决策模型（只问 instructions 非空的规则；渠道/模型缺则此方法不跑）──
	nlRules := make([]Rule, 0, len(rules))
	for _, r := range rules {
		if strings.TrimSpace(r.Instructions) != "" {
			nlRules = append(nlRules, r)
		}
	}
	// 旧配置补未审（用户 11-29 升级裁定 + Fusion 18:01 合成口径）：有自然语言规则要审、
	// 但决策渠道/模型没选齐时，此方法不落「静默跳过」——记一条 unaudited/config_incomplete
	// 的 decisions 行（零调用、零 tokens），其他已配置方法在上面照常执行。
	if len(nlRules) > 0 && (channelID <= 0 || model == "") {
		method := MethodOutcome{Method: MethodDecisions, Reason: ReasonConfigIncomplete, ChannelID: channelID}
		out.Methods = append(out.Methods, method)
		unauditedReasons = append(unauditedReasons, "decisions: "+ReasonConfigIncomplete)
	}
	if len(nlRules) > 0 && channelID > 0 && model != "" {
		started := a.now()
		method := MethodOutcome{Method: MethodDecisions, Model: model, ChannelID: channelID}
		fp := fingerprint(sample, nlRules, model, channelID)
		if sampleUnavailable {
			method.Uncovered = []string{input.Uncovered}
			method.Reason = "uncovered input: " + input.Uncovered
		} else if verdicts, ok := a.cache.get(fp, a.now()); ok {
			method.Audited = true
			out.CacheHit = true
			blocked := applyVerdicts(&out, nlRules, verdicts)
			method.Blocked = blocked
		} else if a.caller == nil {
			method.Audited = false
			method.Reason = "no caller"
		} else {
			verdicts, called, err := a.caller(ctx, SampleContext{ChannelID: channelID, Sample: sample, Model: model}, buildQuestions(nlRules))
			// caller 自报是否真正发出（Fusion 16:20 中-6）：超时/非 200 但已派发也计调用 1。
			method.Called = called
			if err != nil {
				method.Audited = false
				method.Reason = err.Error()
			} else {
				method.Called = true
				a.cache.put(fp, verdicts, a.now())
				method.Audited = true
				blocked := applyVerdicts(&out, nlRules, verdicts)
				method.Blocked = blocked
			}
			if method.Called {
				method.InputTokens = int64(len(sample)) / 4
			}
		}
		method.DurationMs = a.now().Sub(started).Milliseconds()
		out.Methods = append(out.Methods, method)
		if method.Audited {
			anyAudited = true
		} else if method.Reason != "" {
			unauditedReasons = append(unauditedReasons, "decisions: "+method.Reason)
		}
		if method.Blocked {
			out.Blocked = true
			out.Reason = strings.Join(unauditedReasons, "; ")
			return out
		}
	}

	// 整体口径：没有任何方法真正审成 = 未审查（fail-open 放行，调用方记日志）。
	if len(out.Methods) > 0 && !anyAudited {
		out.Audited = false
		out.Reason = strings.Join(unauditedReasons, "; ")
	} else if len(unauditedReasons) > 0 {
		// 部分方法未审但整体仍审过：原因带上，页面/记账可见「此方法未审」。
		out.Reason = strings.Join(unauditedReasons, "; ")
	}
	return out
}

// applyVerdicts 把决策概率套到规则上：超过阈值的进 findings，任一 block 返回 true。
func applyVerdicts(out *Outcome, rules []Rule, verdicts map[string]float64) bool {
	byID := make(map[string]Rule, len(rules))
	for _, r := range rules {
		byID[r.ID] = r
	}
	blocked := false
	for id, p := range verdicts {
		rule, ok := byID[id]
		if !ok || p < rule.Threshold {
			continue
		}
		out.Findings = append(out.Findings, Finding{Method: MethodDecisions, RuleID: id, Name: rule.Name, Action: rule.Action, Probability: p})
		if rule.Action == ActionBlock {
			blocked = true
		}
	}
	return blocked
}

