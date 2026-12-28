// Package requestaudit 按本地词条、OpenAI、决策模型的顺序审查。
// 决策取最新用户消息与未获放行凭证的历史单元；缓存只保留摘要与判定。
package requestaudit

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"strings"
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
//   - 本阶段已解析的真实上游模型；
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
		if r.ReviewToolIntent {
			writePart([]byte("tool-intent-v1"))
		}
		// 阈值按 IEEE-754 位串入哈希：不受浮点转字符串的格式差异影响。
		var threshold [8]byte
		binary.LittleEndian.PutUint64(threshold[:], math.Float64bits(r.Threshold))
		writePart(threshold[:])
	}
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return digest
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

// MethodOutcome 只记录执行过的方法；故障记未审和原因，不伪造违规命中。
type MethodOutcome struct {
	Observed                          bool     `json:"observed,omitempty"`
	Sample                            string   `json:"-"`
	Method                            string   `json:"method"`
	Audited                           bool     `json:"audited"`
	Called                            bool     `json:"called"` // 真打了上游（local 恒 false；openai 429/超时也 true）
	InputTokens                       int64    `json:"input_tokens,omitempty"`
	OutputTokens                      int64    `json:"output_tokens,omitempty"`
	Blocked                           bool     `json:"blocked"`
	DurationMs                        int64    `json:"duration_ms"`
	Categories                        []string `json:"categories,omitempty"` // openai 命中类别
	Estimated                         bool     `json:"-"`
	CacheReadTokens, CacheWriteTokens int64    `json:"-"`
	UpstreamModel                     string   `json:"-"`
	// Uncovered 记录未送审内容的原因，以及显式阈值但上游未回分数的类别。
	Uncovered []string `json:"uncovered,omitempty"`
	Model     string   `json:"model,omitempty"`      // 本方法配置名（可为别名）
	ChannelID int      `json:"channel_id,omitempty"` // 本方法实际走的渠道（记账按它存，Fusion 中-6）
	Reason    string   `json:"reason,omitempty"`
	// 计量口径：历史行为空串；DispatchCount 是真实
	// 派发上游次数，CacheHit 只在真正命中审查结果缓存时为 true，UsageSamples 保留
	// 每批实报用量供按批计价。
	CacheHit          bool         `json:"-"`
	DispatchCount     int64        `json:"-"`
	MissingUsageCalls int64        `json:"-"`
	UsageState        string       `json:"-"`
	UsageSamples      []TokenUsage `json:"-"`
}

type Outcome struct {
	Audited  bool      `json:"audited"` // false=所有方法均未审；是否允许转发单独由 Blocked 表达。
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
	Timeout   time.Duration
	ChannelID int
	Sample    []byte
	Model     string
	Usage     *DecisionUsage
	// Local decoding policy, never sent to the upstream.
	strictScores bool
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
	// ResolveModel is set once at construction. Tests without it pass wire names.
	ResolveModel func(channelID int, configModel string) (string, error)
	proofs       proofCache
	openai       moderationCache
	caller       DecisionsCaller
	moderation   OpenAIModerationCaller
	cache        *fingerprintCache
	now          func() time.Time
}

func NewAuditor(caller DecisionsCaller, moderation OpenAIModerationCaller) *Auditor {
	return &Auditor{caller: caller, moderation: moderation, cache: newFingerprintCache(), now: time.Now}
}

// Resolve before either proof or verdict lookup. A missing mapping target
// is an incomplete method, not a reason to skip the other enabled stages.
func (a *Auditor) resolveMethod(m *MethodOutcome) bool {
	name := strings.TrimSpace(m.Model)
	if m.ChannelID > 0 && name != "" {
		if a.ResolveModel != nil {
			var err error
			name, err = a.ResolveModel(m.ChannelID, name)
			if err != nil {
				m.Reason = err.Error()
				return false
			}
		}
		if name != "" {
			m.UpstreamModel = name
			return true
		}
	}
	m.Reason = ReasonConfigIncomplete
	return false
}

// RequestInput carries a full body, a raw sample, or an uncovered reason.
type RequestInput struct {
	// PolicyScope is the opaque identity of a relay-selected targeted policy.
	// Empty means legacy: do not partition verdicts, proofs or moderation passes.
	PolicyScope        string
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
// fail-open（Audited=false 放行）；仅定向禁止规则显式要求 on_error=block 时，
// 其决策无法确认会终止转发，但不会作为该方法的违规命中。channelID/model 是决策方法的渠道与模型
// （OpenAI 方法的渠道/模型在 cfg.OpenAI 里）。
func (a *Auditor) AuditRequest(ctx context.Context, cfg *Config, channelID int, model string, input RequestInput) Outcome {
	if cfg == nil || !cfg.Enabled {
		return Outcome{Audited: true}
	}
	rules := cfg.activeRules()
	input.PolicyScope = effectiveReviewScope(input.PolicyScope, rules, cfg.Decision)
	sample := Sample(input.Body)
	sampleUnavailable := input.Uncovered != "" && !input.SampleOnly
	out := Outcome{Audited: true}
	anyAudited := false
	unauditedReasons := make([]string, 0, 2)

	// ── 阶段 1：本地字面规则（零上游、零调用数）──
	if local := cfg.localRules(); local != nil && len(local.rules) > 0 {
		started := a.now()
		method := MethodOutcome{Method: MethodLocal, Audited: true, Model: "", UsageState: UsageStateNone}
		if sampleUnavailable {
			method.Audited = false
			method.Uncovered = []string{input.Uncovered}
			method.Reason = "uncovered input: " + input.Uncovered
			unauditedReasons = append(unauditedReasons, "local: "+method.Reason)
		}
		out.Findings, method.Blocked = local.find(string(sample))
		method.applyMode(cfg.Local.Mode, len(out.Findings) > 0)
		method.DurationMs = a.now().Sub(started).Milliseconds()
		out.Methods = append(out.Methods, method)
		anyAudited = method.Audited
		if method.Blocked {
			out.Blocked = true
			return out
		}
	}

	// ── 阶段 2：OpenAI 审查（配置了就跑；无输入/失败只记该方法未审）──
	gray := false
	if cfg.OpenAI != nil && cfg.OpenAI.Mode != ModeOff {
		started := a.now()
		method, zone := a.auditModeration(ctx, cfg, input, &out)
		gray = zone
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
	nlRules := cfg.decisionRules(rules, gray)
	// 旧配置补未审（用户 11-29 升级裁定 + Fusion 18:01 合成口径）：有自然语言规则要审、
	// 但决策渠道/模型没选齐时，此方法不落「静默跳过」——记一条 unaudited/config_incomplete
	// 的 decisions 行（零调用、零 tokens），其他已配置方法在上面照常执行。
	method := MethodOutcome{Method: MethodDecisions, Model: model, ChannelID: channelID, UsageState: UsageStateNone}
	if len(nlRules) > 0 && !a.resolveMethod(&method) {
		out.Blocked = requiredReviewMissing(input.PolicyScope, cfg.Decision.Mode, nlRules, &method, false)
		out.Methods = append(out.Methods, method)
		unauditedReasons = append(unauditedReasons, "decisions: "+method.Reason)
	} else if len(nlRules) > 0 {
		started := a.now()
		audit := a.prepareDecision(input, nlRules, method.UpstreamModel, channelID)
		decision := audit.sample
		method.Sample = string(decision)
		before := len(out.Findings)
		fp := scopedDigest(fingerprint(decision, nlRules, method.UpstreamModel, channelID), input.PolicyScope)
		if audit.withTools {
			// Equal summaries can hide different arguments/results. Bind the local
			// cache to this exact body without sending raw tool payloads or hashes.
			bodyID := sha256.Sum256(input.Body)
			fp = scopedDigest(fp, string(bodyID[:]))
		}
		if sampleUnavailable {
			method.Uncovered = []string{input.Uncovered}
			method.Reason = "uncovered input: " + input.Uncovered
		} else if len(decision) == 0 {
			method.Reason = "no auditable user text (uncovered)"
		} else if verdicts, ok := a.cache.get(fp, a.now()); ok && !audit.incomplete {
			out.CacheHit = true
			method.CacheHit = true
			applyVerdicts(&out, &method, nlRules, verdicts, input.PolicyScope != "")
		} else if a.caller == nil {
			method.Reason = "no caller"
		} else {
			var usage DecisionUsage
			sc := SampleContext{Timeout: cfg.DecisionTimeout, ChannelID: channelID, Sample: decision,
				Model: method.UpstreamModel, Usage: &usage, strictScores: input.PolicyScope != ""}
			verdicts, called, err := a.caller(ctx, sc, buildQuestions(nlRules))
			// caller 自报是否真正发出（Fusion 16:20 中-6）：超时/非 200 但已派发也计调用 1。
			method.Called = called
			reported := decisionUsageReported(usage)
			if err != nil {
				method.Audited = false
				method.Reason = err.Error()
			} else {
				method.Called = true
				if !reported {
					usage.InputTokens = estInputTokens(len(decision))
					method.Estimated = true
				}
				applyVerdicts(&out, &method, nlRules, verdicts, sc.strictScores)
				if len(method.Uncovered) == 0 && !audit.incomplete && method.Audited {
					a.cache.put(fp, verdicts, method.Blocked, a.now())
					if len(out.Findings) == 0 && len(unauditedReasons) == 0 {
						expires := a.now().Add(time.Hour)
						for _, key := range audit.keys {
							a.proofs.remember(key, expires)
						}
					}
				}
			}
			if method.Called {
				method.DispatchCount = 1
				method.InputTokens, method.OutputTokens = usage.InputTokens, usage.OutputTokens
				method.CacheReadTokens, method.CacheWriteTokens = usage.Details.CachedTokens, usage.CacheWriteTokens
				switch {
				case reported:
					method.UsageState = UsageStateReported
					method.UsageSamples = []TokenUsage{{
						InputTokens: method.InputTokens, OutputTokens: method.OutputTokens,
						CacheReadTokens: method.CacheReadTokens, CacheWriteTokens: method.CacheWriteTokens,
					}}
				case method.Estimated:
					method.UsageState = UsageStateEstimated
					method.MissingUsageCalls = 1
				default:
					method.UsageState = UsageStateMissing
					method.MissingUsageCalls = 1
				}
			}
		}
		method.applyMode(cfg.Decision.Mode, len(out.Findings) > before)
		unreviewed := requiredReviewMissing(input.PolicyScope, cfg.Decision.Mode, nlRules, &method, audit.incomplete)
		method.DurationMs = a.now().Sub(started).Milliseconds()
		out.Methods = append(out.Methods, method)
		anyAudited = anyAudited || method.Audited
		if method.Reason != "" {
			unauditedReasons = append(unauditedReasons, "decisions: "+method.Reason)
		}
		if method.Blocked || unreviewed {
			out.Blocked = true
			out.Audited = anyAudited
			out.Reason = strings.Join(unauditedReasons, "; ")
			return out
		}
	}

	// 整体口径：没有任何方法真正审成 = 未审查；是否放行由独立的 Blocked 标记决定。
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
func applyVerdicts(out *Outcome, method *MethodOutcome, rules []Rule, verdicts map[string]float64, strictScores bool) {
	for _, rule := range rules {
		p, ok := verdicts[rule.ID]
		if !ok || strictScores && !(p >= 0 && p <= 1) {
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
