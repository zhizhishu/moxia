// Package auditconfig owns save-side audit configuration validation without
// depending on relay. Schema names also preserve encoding/json error messages.
package auditconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Keep schema/defaults and validation order in parity with requestaudit.ParseConfig.
var ErrInvalidConfig = errors.New("invalid request audit configuration")

type Rule struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Enabled      bool     `json:"enabled"`
	Instructions string   `json:"instructions"`
	Action       string   `json:"action"`
	Threshold    float64  `json:"threshold"`
	Literals     []string `json:"literals,omitempty"`
}

func (r *Rule) UnmarshalJSON(raw []byte) error {
	type plain Rule
	value := plain{Enabled: true, Action: "block", Threshold: 0.8}
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	*r = Rule(value)
	return nil
}

type OpenAIConfig struct {
	ChannelID          int                `json:"channel_id"`
	Model              string             `json:"model"`
	CategoryThresholds map[string]float64 `json:"category_thresholds,omitempty"`
}

type Config struct {
	Enabled           bool          `json:"enabled"`
	Scope             string        `json:"scope,omitempty"`
	ChannelIDs        []int         `json:"channel_ids,omitempty"`
	ChannelID         int           `json:"channel_id"`
	Model             string        `json:"model,omitempty"`
	TextRetentionDays int           `json:"text_retention_days,omitempty"`
	RowRetentionDays  int           `json:"row_retention_days,omitempty"`
	Rules             []Rule        `json:"rules"`
	OpenAI            *OpenAIConfig `json:"openai,omitempty"`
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
// select decisions or OpenAI completely. Runtime legacy tolerance is unchanged.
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
	case "", "off", "global", "channels":
	default:
		return fmt.Errorf("%w: scope must be off, global or channels", ErrInvalidConfig)
	}
	if cfg.OpenAI != nil {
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
	if cfg.Enabled && !(cfg.ChannelID > 0 && cfg.Model != "") && cfg.OpenAI == nil {
		return ErrInvalidConfig
	}
	return nil
}
