package requestaudit

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
)

// 仅保存完整、纯文本、非灰区的放行摘要，灰区必须继续复判。
type moderationCache struct {
	passed   proofCache
	mu       sync.Mutex
	cooldown map[int]time.Time
}

func (c *moderationCache) cooling(id int, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.cooldown[id])
}

func (c *moderationCache) rateLimited(id int, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cooldown == nil {
		c.cooldown = make(map[int]time.Time)
	}
	for key, until := range c.cooldown {
		if !now.Before(until) {
			delete(c.cooldown, key)
		}
	}
	c.cooldown[id] = now.Add(time.Minute)
}

func (a *Auditor) callModeration(ctx context.Context, oc *OpenAIConfig, input ModerationInput) (*ModerationResult, bool, error) {
	result, called, err := a.moderation(ctx, oc.ChannelID, oc.Model, input)
	if err != nil && (strings.HasPrefix(err.Error(), "moderations upstream status 429") || err.Error() == "429") {
		a.openai.rateLimited(oc.ChannelID, a.now())
	}
	return result, called, err
}

func evalDigest(oc *OpenAIConfig, escalate bool) [32]byte {
	// encoding/json 对 string map 键排序，避免遍历顺序影响阈值指纹。
	raw, _ := json.Marshal(struct {
		*OpenAIConfig
		Escalate bool
	}{oc, escalate})
	return sha256.Sum256(raw)
}

func (a *Auditor) auditModeration(ctx context.Context, cfg *Config, input RequestInput, out *Outcome) (MethodOutcome, bool) {
	local := *cfg.OpenAI
	method := MethodOutcome{Method: MethodOpenAI, Model: local.Model, ChannelID: local.ChannelID, UsageState: UsageStateNone}
	if !a.resolveMethod(&method) {
		return method, false
	}
	local.Model = method.UpstreamModel
	oc := &local
	if a.openai.cooling(oc.ChannelID, a.now()) {
		method.Reason = "限流冷却未审"
		return method, false
	}
	escalate := cfg.Decision.Trigger == TriggerEscalate
	gray := false
	moderationInput := extractModerationInput(input)
	method.Uncovered = moderationInput.Uncovered
	method.Sample = moderationInput.Text
	cacheable := len(moderationInput.Images) == 0 && len(method.Uncovered) == 0 && !moderationInput.empty()
	var key [32]byte
	if cacheable {
		digest := evalDigest(oc, escalate)
		key = sha256.Sum256(append(digest[:], moderationInput.Text...))
		key = scopedDigest(key, input.PolicyScope)
		if a.openai.passed.has(key, a.now()) {
			method.Audited = true
			method.CacheHit = true
			return method, false
		}
	}
	if a.moderation == nil {
		method.Reason = "no moderation caller"
	} else if moderationInput.empty() {
		method.Reason = "no auditable input (uncovered)"
	} else {
		result, accounting, err := a.moderateInput(ctx, oc, &moderationInput, escalate)
		// 多图分批审时被追加的未审原因（某几张图没审到）也要进这一行记录。
		method.Uncovered = moderationInput.Uncovered
		method.Called = accounting.called()
		method.DispatchCount = accounting.dispatchCount
		method.MissingUsageCalls = accounting.missingUsage
		method.UsageState = accounting.state()
		method.UsageSamples = accounting.samples
		method.InputTokens = accounting.inputTokens
		method.OutputTokens = accounting.outputTokens
		method.CacheReadTokens = accounting.cacheReadTokens
		method.CacheWriteTokens = accounting.cacheWriteTokens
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
			hits, zone := evaluateStage(oc, result, escalate)
			gray = zone
			method.Categories = hits
			// 显式阈值类别但上游没回分数：不能记为该类别通过（Fusion 中-4）——
			// 记进 uncovered 让页面/日志看到「此类未覆盖」。
			var missingScores []string
			for category := range oc.CategoryThresholds {
				if _, scored := result.CategoryScores[category]; !scored {
					missingScores = append(missingScores, category)
				}
			}
			if len(missingScores) > 0 {
				sort.Strings(missingScores)
				method.Uncovered = append(method.Uncovered, missingScores...)
				prefix := "uncovered categories: "
				if len(missingScores) == len(oc.CategoryThresholds) {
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

	if cacheable && method.Audited && !method.Blocked && !gray && len(method.Uncovered) == 0 {
		a.openai.passed.remember(key, a.now().Add(5*time.Minute))
	}
	method.applyMode(oc.Mode, len(method.Categories) > 0)
	return method, gray
}
