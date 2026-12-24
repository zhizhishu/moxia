package requestaudit

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
)

// Bind request identity and the effective rule revision once, without retaining
// either in the caches. Global/legacy traffic keeps exactly the old keys.
func effectiveReviewScope(scope string, rules []Rule, decision DecisionConfig) string {
	if scope == "" {
		return ""
	}
	h := sha256.New()
	base := fingerprint(nil, rules, "", 0)
	h.Write(base[:])
	// PolicyScope is opaque and may be binary; a JSON string would replace
	// invalid UTF-8 bytes and could collapse two different domains.
	identity := sha256.Sum256([]byte(scope))
	h.Write(identity[:])
	wire := json.NewEncoder(h)
	// These metadata fields contain only strings, booleans and selector IDs.
	// The fixed-size prefix and JSON value boundaries keep each part distinct.
	_ = wire.Encode(decision)
	for _, rule := range rules {
		_ = wire.Encode(rule.Literals)
		_ = wire.Encode(rule.Targets)
		_ = wire.Encode(rule.AlwaysReview)
		_ = wire.Encode(rule.OnError)
	}
	return string(h.Sum(nil))
}

func scopedDigest(base [32]byte, scope string) [32]byte {
	if scope == "" {
		return base
	}
	return sha256.Sum256(append(base[:], scope...))
}

// Called with the selected natural-language rules only.
func needsReviewContext(rules []Rule) bool {
	for _, r := range rules {
		if r.Targets != nil && r.AlwaysReview {
			return true
		}
	}
	return false
}

// A policy may stop forwarding an unreviewed request, but an outage is not a
// positive finding. The relay uses Outcome.Blocked for the terminal response;
// keeping MethodOutcome.Blocked false records a fault as unaudited, not a hit.
func requiredReviewMissing(scope, mode string, rules []Rule, m *MethodOutcome, incomplete bool) bool {
	if scope == "" || mode == ModeOff || mode == ModeObserve || m.Blocked {
		return false
	}
	for _, r := range rules {
		if !r.Enabled || r.Targets == nil || r.Action != ActionBlock || r.OnError != ActionBlock {
			continue
		}
		if !m.Audited || incomplete || slices.Contains(m.Uncovered, r.ID) {
			m.Audited = false
			if m.Reason == "" {
				m.Reason = "incomplete decision sample"
			}
			return true
		}
	}
	return false
}
