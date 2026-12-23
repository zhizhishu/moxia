package intervention

import (
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

const (
	defaultTimeoutSeconds = 1800
	// A held request pins one upstream connection slot, so the registry is capped. Past
	// the cap new failures fall straight through to the client rather than queueing up
	// an unbounded number of blocked goroutines.
	maxPending = 64
)

// Enabled reports the unified automatic-rescue switch (relay_intervention_enabled). It also
// decides whether a failed request is held for operator review. Off means the automatic
// rescue stops for every breaker tier (direct/gentle/standard); an explicit operator rescue
// action is unaffected. Defaults to on.
func Enabled() bool {
	enabled, err := op.SettingGetBool(dbmodel.SettingKeyRelayInterventionEnabled)
	if err != nil {
		return false
	}
	return enabled
}

// Timeout is how long a held request waits for an operator before giving up and letting
// the original error through.
func Timeout() time.Duration {
	seconds, err := op.SettingGetInt(dbmodel.SettingKeyRelayInterventionTimeoutSec)
	if err != nil || seconds <= 0 {
		return defaultTimeoutSeconds * time.Second
	}
	return time.Duration(seconds) * time.Second
}

// NoBreakerRetryBudget is the automatic rescue window (relay_no_breaker_retry_budget_seconds,
// the historical key name is kept for storage compatibility) shared by every breaker tier:
// the scheduler's absolute deadline is min(first-rescuable-failure + this budget, the
// request's total deadline). It works together with intervention.Enabled — either one off
// stops automatic rescue. The configured value is clamped to
// dbmodel.MaxRelayNoBreakerRetryBudgetSeconds (300s), the hard ceiling on the unified
// automatic-recovery window — so a stored value above 300 (from an older build) can never
// pin a relay slot for longer.
func NoBreakerRetryBudget() time.Duration {
	seconds, err := op.SettingGetInt(dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec)
	if err != nil || seconds < 0 {
		seconds = dbmodel.MaxRelayNoBreakerRetryBudgetSeconds
	}
	if seconds > dbmodel.MaxRelayNoBreakerRetryBudgetSeconds {
		seconds = dbmodel.MaxRelayNoBreakerRetryBudgetSeconds
	}
	return time.Duration(seconds) * time.Second
}
