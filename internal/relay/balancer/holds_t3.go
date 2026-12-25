package balancer

import (
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// Wildcard holds (key/channel scope) can be contributed by several live keys on
// the same channel. Each contribution keeps its own deadline so retiring one
// key removes only that key's contribution and recomputes the aggregate maximum
// from the remaining live contributions.
type holdContributionKey struct {
	legacy bool
	owner  observedCredential
}

type holdContribution struct {
	until      time.Time
	rule       string
	endpoint   string
	capability string
	writeSeq   uint64
}

type holdContributions struct {
	items map[holdContributionKey]holdContribution
}

func holdKeyForScope(channelID, keyID int, modelName, scope string) (string, bool) {
	switch scope {
	case model.CircuitRuleScopeModel:
		return holdKey(channelID, keyID, modelName), true
	case model.CircuitRuleScopeKey:
		return holdKey(channelID, keyID, holdAnyModel), true
	case model.CircuitRuleScopeChannel:
		return holdKey(channelID, 0, holdAnyModel), true
	default:
		return "", false
	}
}

func cloneHoldContributions(entry holdEntry) map[holdContributionKey]holdContribution {
	if entry.contributions != nil && entry.contributions.items != nil {
		out := make(map[holdContributionKey]holdContribution, len(entry.contributions.items))
		for key, value := range entry.contributions.items {
			out[key] = value
		}
		return out
	}
	out := make(map[holdContributionKey]holdContribution)
	if !entry.until.IsZero() || entry.writeSeq != 0 {
		out[holdContributionKey{legacy: true}] = holdContribution{
			until:      entry.until,
			rule:       entry.rule,
			endpoint:   entry.endpoint,
			capability: entry.capability,
			writeSeq:   entry.writeSeq,
		}
	}
	return out
}

func buildHoldEntry(contribs map[holdContributionKey]holdContribution, now time.Time) (holdEntry, bool) {
	found := false
	var best holdContribution
	for _, contribution := range contribs {
		if !contribution.until.After(now) {
			continue
		}
		if !found || contribution.until.After(best.until) ||
			(contribution.until.Equal(best.until) && contribution.writeSeq > best.writeSeq) {
			best = contribution
			found = true
		}
	}
	if !found {
		return holdEntry{}, false
	}
	for key, contribution := range contribs {
		if !contribution.until.After(now) {
			delete(contribs, key)
		}
	}
	return holdEntry{
		until:         best.until,
		rule:          best.rule,
		endpoint:      best.endpoint,
		capability:    best.capability,
		writeSeq:      best.writeSeq,
		contributions: &holdContributions{items: contribs},
	}, true
}

func applyHoldContribution(key string, contributor holdContributionKey, until time.Time, rule, endpoint, capability string) bool {
	for {
		current, loaded := globalHolds.Load(key)
		var entry holdEntry
		if loaded {
			entry = current.(holdEntry)
		}
		contribs := cloneHoldContributions(entry)
		if existing, ok := contribs[contributor]; ok && !until.After(existing.until) {
			return loaded
		}
		contribs[contributor] = holdContribution{
			until:      until,
			rule:       rule,
			endpoint:   endpoint,
			capability: capability,
			writeSeq:   nextCircuitRevision(),
		}
		next, ok := buildHoldEntry(contribs, time.Now())
		if !ok {
			return false
		}
		if !loaded {
			if _, loaded := globalHolds.LoadOrStore(key, next); !loaded {
				return true
			}
			continue
		}
		if globalHolds.CompareAndSwap(key, entry, next) {
			return true
		}
	}
}

func mutateHoldEntry(key string, mutate func(holdEntry, map[holdContributionKey]holdContribution) bool) {
	for {
		current, loaded := globalHolds.Load(key)
		if !loaded {
			return
		}
		entry := current.(holdEntry)
		contribs := cloneHoldContributions(entry)
		if !mutate(entry, contribs) {
			return
		}
		if len(contribs) == 0 {
			if globalHolds.CompareAndDelete(key, entry) {
				return
			}
			continue
		}
		next, ok := buildHoldEntry(contribs, time.Now())
		if !ok {
			if globalHolds.CompareAndDelete(key, entry) {
				return
			}
			continue
		}
		if globalHolds.CompareAndSwap(key, entry, next) {
			return
		}
	}
}

func applyHoldForKey(channelID, keyID int, modelName, scope string, cooldown time.Duration, rule, endpoint, capability string, contributor holdContributionKey) bool {
	if cooldown <= 0 {
		return false
	}
	key, ok := holdKeyForScope(channelID, keyID, modelName, scope)
	if !ok {
		return false
	}
	unlock := lockCircuitTuple(channelID, keyID, modelName)
	defer unlock()
	until := time.Now().Add(cooldown)
	applied := applyHoldContribution(key, contributor, until, rule,
		strings.TrimSpace(endpoint), strings.TrimSpace(capability))
	log.Warnf("circuit hold [%s] scope=%s rule=%q for %v", key, scope, rule, cooldown)
	return applied
}

func retireChannelHoldsForKey(channelID, retiredKeyID int, retired observedCredential, hasRetired, hasLiveUnchangedKeys bool) {
	globalHolds.Range(func(key, _ any) bool {
		keyString, ok := key.(string)
		if !ok {
			return true
		}
		parsed, ok := parseCircuitKey(keyString)
		if !ok || parsed.channelID != channelID {
			return true
		}
		switch {
		case parsed.keyID == retiredKeyID:
			globalHolds.Delete(key)
		case parsed.keyID == 0 && hasRetired:
			mutateHoldEntry(keyString, func(_ holdEntry, contribs map[holdContributionKey]holdContribution) bool {
				changed := false
				for contributor := range contribs {
					if contributor.legacy {
						if !hasLiveUnchangedKeys {
							delete(contribs, contributor)
							changed = true
						}
						continue
					}
					if contributor.owner.channelID == channelID && contributor.owner.keyID == retiredKeyID {
						delete(contribs, contributor)
						changed = true
					}
				}
				return changed
			})
		}
		return true
	})
}
