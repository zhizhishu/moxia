// Package requestaudit 发上游前的决策模型风控审查（feat/request-audit）。
// 照抄 gpt-load internal/requestaudit（audit.go / review.go / content.go）的形状：
//   - 配置形状（enabled + scope/scope 渠道列表 + rules[{id,name,enabled,instructions,action,threshold}]，
//     默认 action=block、threshold=0.8）照 audit.go Rule/Config；
//   - sha256 指纹缓存 1 小时、不存原文，照 review.go hashParts + evidence cache；
//     键 = 取样 + 每条启用规则的 id/instructions/action/threshold + 决策模型 + 决策模型渠道
//     （next-1129b 第 3 件：原先只有规则 id，改文本/改模型也会命中旧结论；第 6 件补决策渠道）；
//   - 24KB 取样、2 秒超时、fail-open（失败放行并标「未审查」）照 decisions-api-1128.md §4。
//
// 与 gpt-load 的差异：取样不做头中尾三段摘录——认得出的 chat 形状按「最新一轮用户输入」
// 取样（见 extract_user_input.go：静态系统提示/工具声明不进指纹），其余正文取前 24KB；
// 审查调用走 octopus 自己的渠道闸门/RPM（见 upstream.go），不走 gpt-load 的 group 体系。
package requestaudit

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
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
	Method      string  `json:"method,omitempty"`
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

// MethodOutcome 只记录执行过的方法；失败记 Audited=false 和 Reason，不阻断后续方法。
type MethodOutcome struct {
	Method       string   `json:"method"`
	Audited      bool     `json:"audited"`
	Called       bool     `json:"called"` // 真打了上游（local 恒 false；openai 429/超时也 true）
	InputTokens  int64    `json:"input_tokens,omitempty"`
	OutputTokens int64    `json:"output_tokens,omitempty"`
	Blocked      bool     `json:"blocked"`
	DurationMs   int64    `json:"duration_ms"`
	Categories   []string `json:"categories,omitempty"` // openai 命中类别
	Estimated    bool     `json:"-"`
	CacheReadTokens, CacheWriteTokens int64 `json:"-"`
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

// DecisionsCaller 生产实现见 upstream.go；测试注入 mock。
type DecisionsCaller func(ctx context.Context, sc SampleContext, questions []Question) (map[string]float64, bool, error)

// SampleContext 导出以便 relay 层与测试注入 caller。
type SampleContext struct {
	ChannelID int
	Sample    []byte
	Model     string
	Usage     *DecisionUsage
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
			result, called, err := a.moderateInput(ctx, cfg.OpenAI, &moderationInput)
			// 多图分批审时被追加的未审原因（某几张图没审到）也要进这一行记录。
			method.Uncovered = moderationInput.Uncovered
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
		// 决策样本按「最新一轮用户输入」取（见 extract_user_input.go）：同一条用户指令下
		// 的多步 agent 请求共用一条缓存结论，不会被静态系统提示/工具声明骗成新请求。
		decision := decisionSample(input)
		fp := fingerprint(decision, nlRules, model, channelID)
		if sampleUnavailable {
			method.Uncovered = []string{input.Uncovered}
			method.Reason = "uncovered input: " + input.Uncovered
		} else if verdicts, ok := a.cache.get(fp, a.now()); ok {
			out.CacheHit = true
			applyVerdicts(&out, &method, nlRules, verdicts)
		} else if a.caller == nil {
			method.Reason = "no caller"
		} else {
			var usage DecisionUsage
			verdicts, called, err := a.caller(ctx, SampleContext{ChannelID: channelID, Sample: decision, Model: model, Usage: &usage}, buildQuestions(nlRules))
			// caller 自报是否真正发出（Fusion 16:20 中-6）：超时/非 200 但已派发也计调用 1。
			method.Called = called
			if err != nil {
				method.Audited = false
				method.Reason = err.Error()
			} else {
				method.Called = true
				if usage.InputTokens == 0 && usage.OutputTokens == 0 {
					usage.InputTokens = estInputTokens(len(decision))
					method.Estimated = true
				}
				applyVerdicts(&out, &method, nlRules, verdicts)
				if len(method.Uncovered) == 0 {
					a.cache.put(fp, verdicts, a.now())
				}
			}
			if method.Called {
				method.InputTokens, method.OutputTokens = usage.InputTokens, usage.OutputTokens
				method.CacheReadTokens, method.CacheWriteTokens = usage.Details.CachedTokens, usage.CacheWriteTokens
			}
		}
		method.DurationMs = a.now().Sub(started).Milliseconds()
		out.Methods = append(out.Methods, method)
		anyAudited = anyAudited || method.Audited
		if method.Reason != "" {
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

// 仅完整答复可复用；漏答不抵消已命中的有效规则。
func applyVerdicts(out *Outcome, method *MethodOutcome, rules []Rule, verdicts map[string]float64) {
	for _, rule := range rules {
		p, ok := verdicts[rule.ID]
		if !ok {
			method.Uncovered = append(method.Uncovered, rule.ID)
			continue
		}
		method.Audited = true
		if p < rule.Threshold {
			continue
		}
		out.Findings = append(out.Findings, Finding{Method: MethodDecisions, RuleID: rule.ID, Name: rule.Name, Action: rule.Action, Probability: p})
		method.Blocked = method.Blocked || rule.Action == ActionBlock
	}
	if len(method.Uncovered) > 0 {
		method.Reason = "uncovered rules: " + strings.Join(method.Uncovered, ",")
	}
}
