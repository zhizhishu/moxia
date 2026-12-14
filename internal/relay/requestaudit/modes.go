package requestaudit

import "fmt"

const (
	ModeOff         = "off"
	ModeObserve     = "observe"
	ModeBlock       = "block"
	TriggerAlways   = "always"
	TriggerEscalate = "escalate"
)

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

func (c *Config) normalizeModes() error {
	if c.Decision.Trigger == "" {
		c.Decision.Trigger = TriggerAlways
	}
	if c.Decision.Trigger != TriggerAlways && c.Decision.Trigger != TriggerEscalate {
		return fmt.Errorf("%w: invalid decision.trigger", ErrInvalidConfig)
	}
	modes := []*string{&c.Local.Mode, &c.Decision.Mode}
	if oc := c.OpenAI; oc != nil {
		modes = append(modes, &oc.Mode)
		if g := oc.Gray; g != nil && (g.Low < 0 || g.Low >= g.High || g.High > 1) {
			return fmt.Errorf("%w: openai.gray needs 0 <= low < high <= 1", ErrInvalidConfig)
		}
	}
	for _, mode := range modes {
		switch *mode {
		case "":
			*mode = ModeBlock
		case ModeOff, ModeObserve, ModeBlock:
		default:
			return fmt.Errorf("%w: invalid audit mode %q", ErrInvalidConfig, *mode)
		}
	}
	return nil
}

// 只记录保留命中规则和分数，但不影响后续阶段。
func (m *MethodOutcome) applyMode(mode string, hit bool) {
	if mode == ModeObserve {
		m.Observed = hit
		m.Blocked = false
	}
}

// IntentionalSkip 区分主动关闭/无复判规则与旧版未配齐。后者必须仍记 config_incomplete。
func (c *Config) IntentionalSkip() bool {
	return c.Decision.Mode == ModeOff || c.Decision.Trigger == TriggerEscalate ||
		c.Local.Mode == ModeOff || c.OpenAI != nil && c.OpenAI.Mode == ModeOff
}
