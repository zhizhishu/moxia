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
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Enabled      bool    `json:"enabled"`
	Instructions string  `json:"instructions"`
	Action       string  `json:"action"`    // block | warn
	Threshold    float64 `json:"threshold"` // 命中概率达到该值即触发；默认 0.8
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
	// 启用但未选齐审查渠道/模型不在解析期拒绝（fix/audit-legacy-config）：升级前存在
	// 「已启用+模型留空走默认」的旧配置，解析拒绝会让整条审查链静默跳过、记录全无。
	// 旧配置必须照常加载——运行时按「配置不完整·未审」逐笔记账（见 hook），保存侧由
	// ValidateRequestAuditConfig 单独拒写（不回落默认、不静默跳过，用户 11-29 裁定）。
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
		if strings.TrimSpace(r.Instructions) == "" {
			return nil, fmt.Errorf("%w: rule %q has empty instructions", ErrInvalidConfig, r.ID)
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

// ReasonConfigIncomplete 是「配置不完整·未审」的记录原因常量：记录 reason、日聚合
// config_incomplete 桶、前端标签三处共用同一个字面值。
const ReasonConfigIncomplete = "config_incomplete"

// Incomplete 报告「已启用但审查渠道/模型未选齐」——旧版允许这种配置（留空走默认模型），
// 升级后解析照常接受、运行时每笔记 unaudited/config_incomplete，保存仍拒。
func (c *Config) Incomplete() bool {
	return c != nil && c.Enabled && (c.ChannelID <= 0 || strings.TrimSpace(c.Model) == "")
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
	RuleID      string  `json:"rule_id"`
	Name        string  `json:"name"`
	Action      string  `json:"action"`
	Probability float64 `json:"probability"`
}

type Outcome struct {
	Audited  bool      `json:"audited"` // false=未审查（fail-open 放行）
	Blocked  bool      `json:"blocked"`
	CacheHit bool      `json:"cache_hit"`
	Findings []Finding `json:"findings,omitempty"`
	Reason   string    `json:"reason,omitempty"`
}

// DecisionsCaller 生产实现见 upstream.go（走渠道闸门/RPM/2 秒超时）；
// 测试注入 mock，绝不发真实请求。
type DecisionsCaller func(ctx context.Context, sc SampleContext, questions []Question) (map[string]float64, error)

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
	caller DecisionsCaller
	cache  *fingerprintCache
	now    func() time.Time
}

func NewAuditor(caller DecisionsCaller) *Auditor {
	return &Auditor{caller: caller, cache: newFingerprintCache(), now: time.Now}
}

// Audit 对一段请求正文执行全部启用规则。任何失败/超时 → fail-open：Audited=false 放行。
// channelID 是**决策模型渠道**（问谁判），与「业务渠道要不要审」无关（见 AuditsChannel）。
func (a *Auditor) Audit(ctx context.Context, cfg *Config, channelID int, model string, body []byte) Outcome {
	if cfg == nil || !cfg.Enabled {
		return Outcome{Audited: true}
	}
	rules := cfg.activeRules()
	if len(rules) == 0 {
		return Outcome{Audited: true}
	}
	sample := Sample(body)
	fp := fingerprint(sample, rules, model, channelID)
	if verdicts, ok := a.cache.get(fp, a.now()); ok {
		return finishOutcome(rules, verdicts, true)
	}
	if a.caller == nil {
		return Outcome{Audited: false, Reason: "no caller"}
	}
	verdicts, err := a.caller(ctx, SampleContext{ChannelID: channelID, Sample: sample, Model: model}, buildQuestions(rules))
	if err != nil {
		// fail-open：超时/上游失败都放行，调用方负责记「未审查」日志。
		return Outcome{Audited: false, Reason: err.Error()}
	}
	a.cache.put(fp, verdicts, a.now())
	return finishOutcome(rules, verdicts, false)
}

func finishOutcome(rules []Rule, verdicts map[string]float64, cacheHit bool) Outcome {
	out := Outcome{Audited: true, CacheHit: cacheHit}
	byID := make(map[string]Rule, len(rules))
	for _, r := range rules {
		byID[r.ID] = r
	}
	for id, p := range verdicts {
		rule, ok := byID[id]
		if !ok || p < rule.Threshold {
			continue
		}
		out.Findings = append(out.Findings, Finding{RuleID: id, Name: rule.Name, Action: rule.Action, Probability: p})
		if rule.Action == ActionBlock {
			out.Blocked = true
		}
	}
	return out
}
