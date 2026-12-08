package model

import (
	"sort"
	"sync"
	"time"
)

func (c *Channel) GetChannelKey() ChannelKey {
	// Fetching a key to build an auth header (model sync/discovery) is not the
	// concurrent-request hot path, so it must NOT consume a cooldown probe slot and
	// keeps the historical unthrottled fallback (returns the cooling key if that is all
	// there is) — no behaviour change for that path.
	keys := c.availableChannelKeys(false)
	if len(keys) == 0 {
		return ChannelKey{}
	}
	return keys[0]
}

// ChannelKeyCooldown is how long a key is skipped after a 429, and
// ChannelKeyTransientCooldown the (slightly shorter) skip for transient 5xx
// (502/503/504/520/529). Both are deliberately short and aligned with the runtime
// telemetry backoff base (429→5s, 5xx→3s): relay-style upstreams (e.g. the relay)
// return a bare 429/503 "Service Unavailable" for transient backend overload — with
// no Retry-After — that clears in seconds. On a single-key route these windows are
// the ONLY thing between the client and the upstream, so a long bench (the old 60s)
// turned one transient 429 into a wall of "no available channel" that outlasted a
// CLI's own retry budget — the exact opposite of hitting the relay directly, where
// the client just backs off a few seconds and gets straight back in. Keeping the
// window at a few seconds lets the caller's native retry land right after it and
// succeed like a direct connection, while a genuine sustained rate-limit still
// escalates via the runtime telemetry path (exponential backoff, honoured
// Retry-After) and the per-model circuit breaker. Package defaults, not wired to a
// setting.
var (
	ChannelKeyCooldown          = 5 * time.Second
	ChannelKeyTransientCooldown = 3 * time.Second
	// ChannelKeyAuthErrorCooldown quarantines a key whose last upstream status was
	// 401 (the key itself is invalid/revoked — affects every model, unlike a
	// per-model rate-limit/circuit trip). It is long enough to stop burning requests
	// on a dead key every turn, but still finite so the key is periodically re-probed
	// and self-heals if the 401 was transient. Genuine 403/429/5xx stay on their own
	// (shorter, per-model-circuit) paths; only a key-wide 401 lands here.
	ChannelKeyAuthErrorCooldown = 15 * time.Minute
	// ChannelKeyProbeInterval throttles the all-keys-cooling fallback in
	// GetAvailableChannelKeys: while every enabled key of a channel is cooling down we
	// still let ONE request through per this interval to probe the (single) key so the
	// route self-heals, but make every other concurrent/rapid request fail over (or
	// fail fast) instead of all slamming the just-failed key at once — each of those
	// would otherwise pay a wasted upstream round-trip every turn (the cooldown was
	// effectively toothless for single-key routes). Kept short so a recovered key is
	// re-tried within ~1s; the circuit breaker and Retry-After remain the real recovery
	// governors. Not wired to a setting (same as the cooldown knobs above).
	ChannelKeyProbeInterval = 1 * time.Second
)

// cooldownProbeLastAdmit records, per channel ID, the last time GetAvailableChannelKeys
// admitted a cooldown-fallback probe. cooldownProbeMu guards it so the check-and-record
// is atomic: under a concurrent burst exactly one request per ChannelKeyProbeInterval is
// admitted and the rest get an empty key set. The map is bounded by the number of
// channels (a handful of time.Time entries) so it needs no eviction.
var (
	cooldownProbeMu        sync.Mutex
	cooldownProbeLastAdmit = map[int]time.Time{}
)

// admitCooldownProbe reports whether GetAvailableChannelKeys may surface the cooling
// fallback key for channelID right now, recording the admission when it returns true.
// A channelID of 0 (an unpersisted channel, e.g. in unit tests) has no stable identity
// to throttle on, so it is never throttled — preserving the "never fully black out a
// single usable key" fallback.
func admitCooldownProbe(channelID int, now time.Time) bool {
	if channelID == 0 {
		return true
	}
	cooldownProbeMu.Lock()
	defer cooldownProbeMu.Unlock()
	if last, ok := cooldownProbeLastAdmit[channelID]; ok && now.Sub(last) < ChannelKeyProbeInterval {
		return false
	}
	cooldownProbeLastAdmit[channelID] = now
	return true
}

// keyCooldownWindow returns how long a key whose last upstream status was code
// should be skipped, and whether any cooldown applies. 429 and transient 5xx
// (502/503/504/520/529) both use short windows — relay upstreams use them
// interchangeably for "backend busy" — while genuine rate-limits escalate via the
// runtime path's exponential backoff and Retry-After.
func keyCooldownWindow(code int) (time.Duration, bool) {
	switch code {
	case 401:
		// Key-wide auth failure (invalid/revoked) — quarantine longer so we stop
		// retrying a dead key every turn, but keep it finite for periodic re-probe.
		return ChannelKeyAuthErrorCooldown, true
	case 429:
		return ChannelKeyCooldown, true
	case 502, 503, 504, 520, 529:
		return ChannelKeyTransientCooldown, true
	}
	return 0, false
}

// GetAvailableChannelKeys returns the keys the relay hot path may try for this channel,
// in priority order. When every enabled key is cooling down it throttles the fallback
// probe (see availableChannelKeys / ChannelKeyProbeInterval) so a burst of concurrent
// requests does not all slam the just-failed key.
func (c *Channel) GetAvailableChannelKeys() []ChannelKey {
	return c.availableChannelKeys(true)
}

// GetAvailableChannelKeysLastResort returns the tryable keys WITHOUT the hot-path
// probe throttle: when every enabled key is only briefly cooling, it still surfaces
// them so the request reaches the upstream instead of the route blacking out. The
// relay uses this only on the final candidate channel (no peer left to spill over to),
// so a single-route client's retry behaves like a direct upstream connection — the
// throttle still governs earlier candidates that DO have peers to spread onto. The
// circuit breaker remains the real backstop against hammering a genuinely dead key.
func (c *Channel) GetAvailableChannelKeysLastResort() []ChannelKey {
	return c.availableChannelKeys(false)
}

// availableChannelKeys computes the tryable keys. throttleFallback gates the
// all-keys-cooling fallback: when true (the request hot path) at most one probe per
// ChannelKeyProbeInterval is surfaced, so excess concurrent requests get an empty set
// and fail over / fast instead of hammering the just-failed key; when false (auth-header
// fetch) the fallback is unthrottled, preserving the historical never-black-out
// behaviour. The throttle only ever engages on the fallback — as long as at least one
// key is not cooling down, callers get the full ready set unchanged.
func (c *Channel) availableChannelKeys(throttleFallback bool) []ChannelKey {
	if c == nil || len(c.Keys) == 0 {
		return nil
	}

	nowSec := time.Now().Unix()
	keys := make([]ChannelKey, 0, len(c.Keys))
	cooled := make([]ChannelKey, 0, len(c.Keys))

	for _, k := range c.Keys {
		if !k.Enabled || k.ChannelKey == "" {
			continue
		}
		if window, ok := keyCooldownWindow(k.StatusCode); ok && k.LastUseTimeStamp > 0 &&
			nowSec-k.LastUseTimeStamp < int64(window/time.Second) {
			cooled = append(cooled, k)
			continue
		}
		keys = append(keys, k)
	}

	// Never black out a route that still has a usable key: if every enabled key is
	// only cooling down, fall back to them so the circuit breaker and Retry-After
	// remain the real recovery governors instead of returning "no available
	// channel" for the whole window (critical for single-key routes). On the hot path
	// this fallback is rate-limited (admitCooldownProbe): at most one probe per
	// ChannelKeyProbeInterval, so a concurrent burst does not all re-hit the just-failed
	// key (each paying a wasted round-trip). The && short-circuits so a probe slot is
	// only consumed when there is actually a cooling key to fall back to.
	if len(keys) == 0 {
		if len(cooled) > 0 && (!throttleFallback || admitCooldownProbe(c.ID, time.Now())) {
			keys = cooled
		}
	}

	sortChannelKeysByStrategy(keys, c.KeySelectStrategy)
	return keys
}

// sortChannelKeysByStrategy orders keys in place per the channel's key-select strategy.
// Shared by the cooldown-aware hot path (availableChannelKeys) and the cooldown-ignoring
// GetAllEnabledChannelKeys so both honour "同 key 优先" vs "成本均衡" identically.
func sortChannelKeysByStrategy(keys []ChannelKey, strategy KeySelectStrategy) {
	switch strategy {
	case KeySelectStrategySticky:
		// 同 key 优先: order by key ID so the same (lowest-ID) healthy key is always
		// tried first regardless of cost — maximising prompt-cache affinity.
		sort.SliceStable(keys, func(i, j int) bool {
			return keys[i].ID < keys[j].ID
		})
	default:
		// 成本均衡(默认/历史行为): spread load toward the least-used key by cost.
		sort.SliceStable(keys, func(i, j int) bool {
			return keys[i].TotalCost < keys[j].TotalCost
		})
	}
}

// GetAllEnabledChannelKeys returns every enabled, non-empty key in the channel's
// configured select-strategy order, WITHOUT any cooldown/quarantine filtering or
// fallback throttling. It backs the per-channel DisableCircuitBreaker mode: such a
// channel forwards every request to the upstream exactly like a direct client, so a key
// that just returned 429/5xx/401 must NOT be benched — the client's own retry keeps
// hammering the upstream to claw back capacity. Regular channels never call this; they
// stay on GetAvailableChannelKeys with its cooldown discipline.
func (c *Channel) GetAllEnabledChannelKeys() []ChannelKey {
	if c == nil || len(c.Keys) == 0 {
		return nil
	}
	keys := make([]ChannelKey, 0, len(c.Keys))
	for _, k := range c.Keys {
		if !k.Enabled || k.ChannelKey == "" {
			continue
		}
		keys = append(keys, k)
	}
	sortChannelKeysByStrategy(keys, c.KeySelectStrategy)
	return keys
}
