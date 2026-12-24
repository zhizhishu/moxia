package requestaudit

import (
	"slices"

	"github.com/zhizhishu/moxia/internal/policyscope"
)

// HasTargetRules reports whether request-side rule selection is needed.
// A disabled rule never extends scope. An explicit off (or unknown mode)
// disables both scopes; a missing legacy scope still grants no public access.
func (c *Config) HasTargetRules() bool {
	if c == nil || !c.Enabled {
		return false
	}
	mode, ok := policyscope.NormalizeScopeMode(c.Scope)
	if !ok || mode == ScopeOff {
		return false
	}
	for _, r := range c.Rules {
		if r.Enabled && r.Targets != nil {
			return true
		}
	}
	return false
}

// AppliesTo is the allocation-free input gate. It never changes the public
// ScopeAllows/AuditsTarget used by existing callers, including reply guard.
func (c *Config) AppliesTo(userID, planID, channelID int) bool {
	public := c.AuditsTarget(planID, channelID)
	if !c.HasTargetRules() {
		return public
	}
	return c.selectTargetRules(userID, planID, channelID, public, nil)
}

// ForTarget returns a read-only config for a single request candidate. The
// unchanged legacy path reuses the prepared snapshot and local matcher.
func (c *Config) ForTarget(userID, planID, channelID int) *Config {
	public := c.AuditsTarget(planID, channelID)
	if !c.HasTargetRules() {
		if public {
			return c
		}
		return nil
	}
	var rules []Rule
	if !c.selectTargetRules(userID, planID, channelID, public, &rules) {
		return nil
	}
	view := *c
	view.Rules = rules
	// OpenAI is a common pre-review stage for every authorized audit,
	// including a specific target outside the shared scope. It does not
	// independently grant input scope outside the shared scope.
	view.localMatcher = nil
	view.PrepareLocalRules()
	return &view
}

// A nil out is a membership probe. Otherwise select all matching enabled
// rules in the original order so a warn cannot shadow a later block.
func (c *Config) selectTargetRules(userID, planID, channelID int, public bool, out *[]Rule) bool {
	if !public {
		// Reuse precisely the shared exclusions without requiring a public
		// inclusion. The master switch and explicit off were checked first.
		allowed := c.policyScope()
		allowed.Scope = ScopeGlobal
		if !allowed.Allows(planID, channelID) {
			return false
		}
	}
	any := public && c.OpenAI != nil && c.OpenAI.Mode != ModeOff
	if any && out == nil {
		return true
	}
	for _, r := range c.Rules {
		if !r.Enabled {
			continue
		}
		t := r.Targets
		if t == nil {
			if !public {
				continue
			}
		} else {
			if !(userID > 0 && slices.Contains(t.UserIDs, userID) ||
				planID > 0 && slices.Contains(t.PlanIDs, planID) ||
				channelID > 0 && slices.Contains(t.ChannelIDs, channelID)) {
				continue
			}
			r.AlwaysReview = true
		}
		if out == nil {
			return true
		}
		// The view owns the rule slice and its mutable per-rule data. Other
		// config sections remain immutable, shared with the settings snapshot.
		r.Literals = slices.Clone(r.Literals)
		if t != nil {
			r.Targets = &RuleTargets{
				UserIDs: slices.Clone(t.UserIDs), PlanIDs: slices.Clone(t.PlanIDs),
				ChannelIDs: slices.Clone(t.ChannelIDs),
			}
		}
		*out = append(*out, r)
		any = true
	}
	return any
}
