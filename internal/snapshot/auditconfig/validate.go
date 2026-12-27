// Package auditconfig owns save-side audit configuration validation without
// depending on relay. Schema names also preserve encoding/json error messages.
package auditconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Keep schema/defaults and validation order in parity with requestaudit.ParseConfig.
var ErrInvalidConfig = errors.New("invalid request audit configuration")

type Rule struct {
	Targets      *RuleTargets `json:"targets,omitempty"`
	OnError      string       `json:"on_error,omitempty"`
	AlwaysReview bool         `json:"always_review,omitempty"`
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Enabled      bool         `json:"enabled"`
	Instructions string       `json:"instructions"`
	Action       string       `json:"action"`    // block | warn
	Threshold    float64      `json:"threshold"` // default 0.8
	// Literals are local, case-insensitive substrings. Instructions remain
	// independent model questions; a rule can use either method or both.
	Literals []string `json:"literals,omitempty"`
	// Add structural context only to an already selected decision.
	ReviewToolIntent bool `json:"review_tool_intent,omitempty"`
}

func (r *Rule) UnmarshalJSON(raw []byte) error {
	type plain Rule
	value := plain{Enabled: true, Action: "block", Threshold: 0.8}
	fields := struct {
		*plain
		Targets targetOption `json:"targets"`
		OnError errorOption  `json:"on_error"`
	}{plain: &value}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	value.Targets = fields.Targets.value
	value.OnError = string(fields.OnError)
	*r = Rule(value)
	return nil
}

type OpenAIConfig struct {
	Mode               string             `json:"mode,omitempty"`
	Gray               *GrayZone          `json:"gray,omitempty"`
	ChannelID          int                `json:"channel_id"`
	Model              string             `json:"model"`
	CategoryThresholds map[string]float64 `json:"category_thresholds,omitempty"`
}

type StageConfig struct {
	Mode string `json:"mode,omitempty"`
}

type DecisionConfig struct {
	Mode    string `json:"mode,omitempty"`
	Trigger string `json:"trigger,omitempty"`
}

type GrayZone struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

type ReplyGuardConfig struct {
	Standalone     bool             `json:"standalone,omitempty"`
	Enabled        bool             `json:"enabled"`
	Message        string           `json:"message,omitempty"`
	CheckReasoning bool             `json:"check_reasoning,omitempty"`
	Rules          []ReplyGuardRule `json:"rules,omitempty"`
}

type ReplyGuardRule struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Enabled        bool     `json:"enabled"`
	Keywords       []string `json:"keywords,omitempty"`
	SkipModels     []string `json:"skip_models,omitempty"`
	Regexes        []string `json:"regexes,omitempty"`
	CaseSensitive  bool     `json:"case_sensitive,omitempty"`
	CheckReasoning bool     `json:"check_reasoning,omitempty"`
}

type requestAuditPlanChannel struct {
	PlanID    int `json:"plan_id"`
	ChannelID int `json:"channel_id"`
}

type Config struct {
	PlanIDs             []int                     `json:"plan_ids"`
	PlanChannels        []requestAuditPlanChannel `json:"plan_channels"`
	ExcludePlanIDs      []int                     `json:"exclude_plan_ids"`
	ExcludeChannelIDs   []int                     `json:"exclude_channel_ids"`
	ExcludePlanChannels []requestAuditPlanChannel `json:"exclude_plan_channels"`
	Local               StageConfig               `json:"local,omitempty"`
	Decision            DecisionConfig            `json:"decision,omitempty"`
	ReplyGuard          *ReplyGuardConfig         `json:"reply_guard,omitempty"`
	BlockResponseMode   string                    `json:"block_response_mode,omitempty"`
	BlockMessage        string                    `json:"block_message,omitempty"`
	Enabled             bool                      `json:"enabled"`
	Scope               string                    `json:"scope,omitempty"`
	ChannelIDs          []int                     `json:"channel_ids,omitempty"`
	ChannelID           int                       `json:"channel_id"`
	Model               string                    `json:"model,omitempty"`
	TextRetentionDays   int                       `json:"text_retention_days,omitempty"`
	RowRetentionDays    int                       `json:"row_retention_days,omitempty"`
	Rules               []Rule                    `json:"rules"`
	OpenAI              *OpenAIConfig             `json:"openai,omitempty"`
}

func validCategory(category string) bool {
	switch category {
	case "harassment", "harassment/threatening", "hate", "hate/threatening",
		"illicit", "illicit/violent", "self-harm", "self-harm/instructions", "self-harm/intent",
		"sexual", "sexual/minors", "violence", "violence/graphic":
		return true
	}
	return false
}

// Validate preserves runtime parsing validation, then requires enabled saves to
// select at least one complete method: decisions (channel_id + model), the OpenAI
// block, or a usable local literal on an enabled rule. A half Decisions pair is
// rejected even when another method is configured. Runtime legacy tolerance is
// unchanged: ParseConfig still accepts old enabled-but-incomplete settings and the
// relay records them as unaudited/config_incomplete.
func Validate(raw string) error {
	cfg := &Config{}
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), cfg); err != nil {
		// encoding/json includes the root package in some type errors. Keep the
		// historical public message even though the schema now lives here.
		message := strings.ReplaceAll(err.Error(), "auditconfig.", "requestaudit.")
		return fmt.Errorf("%w: %s", ErrInvalidConfig, message)
	}
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.Scope = strings.ToLower(strings.TrimSpace(cfg.Scope))
	switch cfg.Scope {
	case "", "off", "global", "channels", "custom":
	default:
		return fmt.Errorf("%w: scope must be off, global or channels", ErrInvalidConfig)
	}
	if err := validateStages(cfg); err != nil {
		return err
	}
	if cfg.OpenAI != nil && cfg.OpenAI.Mode != "off" {
		if cfg.OpenAI.ChannelID <= 0 {
			return fmt.Errorf("%w: openai audit channel is required", ErrInvalidConfig)
		}
		if strings.TrimSpace(cfg.OpenAI.Model) == "" {
			return fmt.Errorf("%w: openai audit model is required", ErrInvalidConfig)
		}
		for category, threshold := range cfg.OpenAI.CategoryThresholds {
			if !validCategory(category) {
				return fmt.Errorf("%w: unknown openai moderation category %q", ErrInvalidConfig, category)
			}
			if threshold <= 0 || threshold > 1 {
				return fmt.Errorf("%w: openai category %q threshold must be in (0,1]", ErrInvalidConfig, category)
			}
		}
	}
	seen := map[string]bool{}
	for i := range cfg.Rules {
		r := &cfg.Rules[i]
		r.ID = strings.TrimSpace(r.ID)
		if r.ID == "" {
			return fmt.Errorf("%w: rule %d has empty id", ErrInvalidConfig, i)
		}
		if seen[r.ID] {
			return fmt.Errorf("%w: duplicate rule id %q", ErrInvalidConfig, r.ID)
		}
		seen[r.ID] = true
		if strings.TrimSpace(r.Instructions) == "" && len(r.Literals) == 0 {
			return fmt.Errorf("%w: rule %q needs instructions or literals", ErrInvalidConfig, r.ID)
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
				return fmt.Errorf("%w: rule %q needs instructions or literals", ErrInvalidConfig, r.ID)
			}
		}
		if r.Action != "block" && r.Action != "warn" {
			return fmt.Errorf("%w: rule %q action must be block or warn", ErrInvalidConfig, r.ID)
		}
		if r.Threshold <= 0 || r.Threshold > 1 {
			return fmt.Errorf("%w: rule %q threshold must be in (0,1]", ErrInvalidConfig, r.ID)
		}
	}
	if cfg.Enabled {
		decisionsChannel := cfg.ChannelID > 0
		decisionsModel := cfg.Model != ""
		decisionsReady := decisionsChannel && decisionsModel
		switch {
		case decisionsChannel != decisionsModel:
			// 半选决策模型（只填渠道或只填模型）不是「旧配置没选齐」，是坏配置，
			// 配了 OpenAI 块也不能放过。OpenAI 缺省时保持哨兵原样，好让保存/解析
			// 对比测试逐字节一致：运行时 ParseConfig 照旧容忍这种旧配置并逐笔记
			// config_incomplete，保存侧不允许再写进来。
			if cfg.OpenAI == nil {
				return ErrInvalidConfig
			}
			return fmt.Errorf("%w: decisions audit needs both channel_id and model", ErrInvalidConfig)
		case !decisionsReady && cfg.Decision.Mode == "" && cfg.Decision.Trigger == "" && (cfg.OpenAI == nil || cfg.OpenAI.Mode == "off") && (cfg.ReplyGuard == nil || !cfg.ReplyGuard.Enabled) && !hasUsableEnabledLiteral(cfg.Rules):
			// 启用但一种方法都没选齐：决策模型（渠道+模型）、OpenAI 块、本地字面
			// 词条，至少其一。只有 instructions 的规则要送去决策模型，不算独立方法；
			// 停用规则里的词条也不生效（本地阶段只跑启用规则）。
			return ErrInvalidConfig
		}
	}
	return validateTargets(cfg)
}

// hasUsableEnabledLiteral reports whether at least one enabled rule carries a
// literal that survives trimming. Rule literals were already cleaned in the loop
// above, so whitespace-only entries cannot reach here; the trim is repeated so the
// check stays correct if that cleaning block ever moves.
func hasUsableEnabledLiteral(rules []Rule) bool {
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		for _, literal := range r.Literals {
			if strings.TrimSpace(literal) != "" {
				return true
			}
		}
	}
	return false
}

func validateTargets(cfg *Config) error {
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
				return fmt.Errorf("%w: %s must only contain positive integers", ErrInvalidConfig, field.name)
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
				return fmt.Errorf("%w: %s entries need a positive plan_id and channel_id", ErrInvalidConfig, field.name)
			}
		}
	}
	if !cfg.Enabled {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Scope)) {
	case "channels", "custom":
		if !hasPositiveAuditTarget(cfg) {
			return fmt.Errorf("%w: channels scope needs at least one channel, plan or plan channel target", ErrInvalidConfig)
		}
	}
	return nil
}

// hasPositiveAuditTarget 报告「包含」侧是否还有读侧认的合法目标：渠道/方案 ID 必须 >0，
// pair 必须双正。不能只看 len()：channel_ids 是历史字段，读取侧容忍混合脏值——
// [0, -1] 或 [null] 归一后一条不剩，读侧就是 scope=off；存进来等于「启用但什么都不审」。
// 新字段（plan_ids / plan_channels）在到这里之前已经严格校验过都是正数/双正 pair，
// 所以这里只需判渠道维度原值里还有没有正数，新字段非空即可（不再重复一套校验）。
func hasPositiveAuditTarget(cfg *Config) bool {
	for _, r := range cfg.Rules {
		// Non-nil only after strict target validation, including disabled rules.
		if r.Enabled && r.Targets != nil {
			return true
		}
	}
	for _, id := range cfg.ChannelIDs {
		if id > 0 {
			return true
		}
	}
	return len(cfg.PlanIDs) > 0 || len(cfg.PlanChannels) > 0
}

func validateStages(cfg *Config) error {
	switch strings.ToLower(strings.TrimSpace(cfg.BlockResponseMode)) {
	case "", "friendly_refusal", "http_400":
	default:
		return fmt.Errorf("%w: block_response_mode must be friendly_refusal or http_400", ErrInvalidConfig)
	}
	if utf8.RuneCountInString(strings.TrimSpace(cfg.BlockMessage)) > 500 {
		return fmt.Errorf("%w: block_message must be at most 500 characters", ErrInvalidConfig)
	}
	switch cfg.Decision.Trigger {
	case "", "always", "escalate":
	default:
		return fmt.Errorf("%w: invalid decision.trigger", ErrInvalidConfig)
	}
	modes := []string{cfg.Local.Mode, cfg.Decision.Mode}
	if o := cfg.OpenAI; o != nil {
		modes = append(modes, o.Mode)
		if g := o.Gray; g != nil && (g.Low < 0 || g.Low >= g.High || g.High > 1) {
			return fmt.Errorf("%w: openai.gray needs 0 <= low < high <= 1", ErrInvalidConfig)
		}
	}
	for _, mode := range modes {
		switch mode {
		case "", "off", "observe", "block":
		default:
			return fmt.Errorf("%w: invalid audit mode %q", ErrInvalidConfig, mode)
		}
	}
	return validateReplyGuard(cfg.ReplyGuard)
}

// 同步 requestaudit 的保存约束，包括尚未启用的规则。运行时才容忍单条旧坏规则。
func validateReplyGuard(guard *ReplyGuardConfig) error {
	if guard == nil {
		return nil
	}
	if utf8.RuneCountInString(strings.TrimSpace(guard.Message)) > 500 || len(guard.Rules) > 100 {
		return fmt.Errorf("%w: reply_guard: message exceeds 500 runes or more than 100 rules", ErrInvalidConfig)
	}
	seen := map[string]bool{}
	for i, r := range guard.Rules {
		id := strings.TrimSpace(r.ID)
		if id == "" || seen[id] {
			return fmt.Errorf("%w: reply_guard.rules[%d].id: empty or duplicate", ErrInvalidConfig, i)
		}
		seen[id] = true
		if len(r.SkipModels) > 100 {
			return fmt.Errorf("%w: reply_guard.rules[%d] exceeds 100 skip_models", ErrInvalidConfig, i)
		}
		for j, s := range r.SkipModels {
			if utf8.RuneCountInString(strings.TrimSpace(s)) > 128 {
				return fmt.Errorf("%w: reply_guard.rules[%d].skip_models[%d] exceeds 128 runes", ErrInvalidConfig, i, j)
			}
		}
		keywords, patterns := map[string]bool{}, map[string]bool{}
		for j, s := range r.Keywords {
			kw := strings.TrimSpace(s)
			if kw == "" {
				continue
			}
			if utf8.RuneCountInString(kw) > 128 {
				return fmt.Errorf("%w: reply_guard.rules[%d].keywords[%d] exceeds 128 runes", ErrInvalidConfig, i, j)
			}
			keywords[kw] = true
		}
		for j, s := range r.Regexes {
			pattern := strings.TrimSpace(s)
			if pattern == "" || patterns[pattern] {
				continue
			}
			if len(pattern) > 1024 {
				return fmt.Errorf("%w: reply_guard.rules[%d].pattern (regexes[%d]) exceeds 1024 bytes", ErrInvalidConfig, i, j)
			}
			patterns[pattern] = true
			if !r.CaseSensitive {
				pattern = "(?i)" + pattern
			}
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("%w: reply_guard.rules[%d].pattern (regexes[%d]): %v", ErrInvalidConfig, i, j, err)
			}
		}
		if len(keywords)+len(patterns) > 200 {
			return fmt.Errorf("%w: reply_guard.rules[%d] exceeds 200 patterns", ErrInvalidConfig, i)
		}
	}
	return nil
}
