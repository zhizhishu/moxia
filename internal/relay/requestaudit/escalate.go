package requestaudit

import "strings"

// 只有复判模式使用灰区。旧配置和 always 保留上游分类标记与旧阈值语义。
func evaluateStage(oc *OpenAIConfig, result *ModerationResult, escalate bool) ([]string, bool) {
	if !escalate {
		return evaluateModeration(result.Categories, result.CategoryScores, oc.CategoryThresholds), false
	}
	zone := GrayZone{Low: .30, High: .75}
	if oc.Gray != nil {
		zone = *oc.Gray
	}
	thresholds := make(map[string]float64, len(result.CategoryScores)+len(oc.CategoryThresholds))
	for category, threshold := range oc.CategoryThresholds {
		thresholds[category] = threshold
	}
	gray := false
	for category, score := range result.CategoryScores {
		high, set := thresholds[category]
		if !set {
			high = zone.High
			thresholds[category] = high
		}
		if score >= zone.Low && score < high {
			gray = true
		}
	}
	return evaluateModeration(result.Categories, result.CategoryScores, thresholds), gray
}

func (c *Config) decisionRules(rules []Rule, gray bool) []Rule {
	if c.Decision.Mode == ModeOff {
		return nil
	}
	var selected []Rule
	for _, r := range rules {
		if c.Decision.Trigger == TriggerEscalate && !gray && !r.AlwaysReview {
			continue
		}
		if strings.TrimSpace(r.Instructions) != "" {
			selected = append(selected, r)
		}
	}
	return selected
}
