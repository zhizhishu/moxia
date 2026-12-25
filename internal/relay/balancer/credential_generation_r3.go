package balancer

import (
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// observedCredential identifies one observed key generation. Health writes carry
// this identity so a retired generation's callback can be refused at the commit
// boundary and a rotation can retire only that generation's state.
type observedCredential struct {
	channelID  int
	keyID      int
	generation int
	material   string
}

func credentialFromKey(key model.ChannelKey) (observedCredential, bool) {
	if key.ID <= 0 || key.ChannelID <= 0 {
		return observedCredential{}, false
	}
	return observedCredential{
		channelID:  key.ChannelID,
		keyID:      key.ID,
		generation: key.CredentialGeneration,
		material:   key.ChannelKey,
	}, true
}

func (c observedCredential) matches(key model.ChannelKey) bool {
	return c.channelID == key.ChannelID && c.keyID == key.ID &&
		c.generation == key.CredentialGeneration && c.material == key.ChannelKey
}

type holdOwnership struct {
	owner    observedCredential
	writeSeq uint64
}

var holdOwners sync.Map // hold key string -> holdOwnership

type protectionOwnership struct {
	owner observedCredential
	seq   uint64
}

var protectionOwners sync.Map // channelID -> protectionOwnership

var runtimeAggregateOwners sync.Map // runtimeKey(channel,0,model) -> observedCredential

func observedKeyIsCurrent(key model.ChannelKey) bool {
	if key.ID <= 0 || key.ChannelID <= 0 {
		return true
	}
	return op.ChannelKeyObservationCurrent(key)
}

func init() {
	op.ChannelCredentialTransitionHook = retireChannelCredentialHealth
}

// retireChannelCredentialHealth runs under op's credential commit lock, before
// any new-generation health write can pass the boundary. It retires only keys
// whose identity disappeared or changed; unchanged sibling keys keep state.
func retireChannelCredentialHealth(previous, current model.Channel) {
	if previous.ID <= 0 {
		return
	}
	liveByID := make(map[int]model.ChannelKey, len(current.Keys))
	if current.ID == previous.ID {
		for _, key := range current.Keys {
			liveByID[key.ID] = key
		}
	}
	hasLiveUnchangedKeys := false
	for _, oldKey := range previous.Keys {
		if live, ok := liveByID[oldKey.ID]; ok && sameObservedKeyIdentity(oldKey, live) {
			hasLiveUnchangedKeys = true
			break
		}
	}
	for _, oldKey := range previous.Keys {
		live, ok := liveByID[oldKey.ID]
		if ok && sameObservedKeyIdentity(oldKey, live) {
			continue
		}
		retireKeyHealth(previous.ID, oldKey, hasLiveUnchangedKeys)
	}
}

func sameObservedKeyIdentity(a, b model.ChannelKey) bool {
	return a.ID == b.ID && a.ChannelID == b.ChannelID && a.ChannelKey == b.ChannelKey &&
		a.CredentialGeneration == b.CredentialGeneration
}

func retireKeyHealth(channelID int, oldKey model.ChannelKey, hasLiveUnchangedKeys bool) {
	retired, hasRetired := credentialFromKey(oldKey)
	retiredKeyID := oldKey.ID

	globalBreaker.Range(func(key, _ any) bool {
		keyString, ok := key.(string)
		if !ok {
			return true
		}
		parsed, ok := parseCircuitKey(keyString)
		if ok && parsed.channelID == channelID && parsed.keyID == retiredKeyID {
			globalBreaker.Delete(key)
		}
		return true
	})

	globalHolds.Range(func(key, _ any) bool {
		keyString, ok := key.(string)
		if !ok {
			return true
		}
		parsed, ok := parseCircuitKey(keyString)
		if !ok || parsed.channelID != channelID {
			return true
		}
		remove := false
		switch {
		case parsed.keyID == retiredKeyID:
			remove = true
		case parsed.keyID == 0 && hasRetired:
			if value, ok := holdOwners.Load(keyString); ok {
				ownership := value.(holdOwnership)
				if ownership.owner == retired {
					remove = true
				}
			} else if !hasLiveUnchangedKeys {
				// Legacy untagged wildcard hold: safe to retire only when the
				// channel has no unchanged live key that could own it.
				remove = true
			}
		}
		if remove {
			globalHolds.Delete(key)
			holdOwners.Delete(keyString)
		}
		return true
	})

	globalRuntimeTelemetry.Range(func(key, value any) bool {
		keyString, ok := key.(string)
		if !ok {
			return true
		}
		parsed, ok := parseCircuitKey(keyString)
		if !ok || parsed.channelID != channelID {
			return true
		}
		if parsed.keyID == retiredKeyID {
			globalRuntimeTelemetry.Delete(key)
			return true
		}
		if parsed.keyID == 0 && hasRetired {
			if owner, ok := runtimeAggregateOwners.Load(keyString); ok && owner.(observedCredential) == retired {
				if entry, ok := value.(*runtimeEntry); ok {
					entry.mu.Lock()
					entry.cooldownUntil = time.Time{}
					entry.consecutiveFailures = 0
					entry.lastFailure = time.Time{}
					entry.requestFailed = 0
					entry.mu.Unlock()
				}
				runtimeAggregateOwners.Delete(keyString)
			}
		}
		return true
	})

	protection.Lock()
	if p, ok := protection.rows[channelID]; ok {
		remove := false
		if value, hasOwner := protectionOwners.Load(channelID); hasOwner {
			ownership := value.(protectionOwnership)
			if hasRetired && ownership.owner == retired {
				remove = true
			}
		} else if p.target.KeyID == retiredKeyID {
			remove = true
		}
		if remove {
			delete(protection.rows, channelID)
			protectionOwners.Delete(channelID)
		}
	}
	protection.Unlock()

	matches := func(key string) bool {
		parsed, ok := parseCircuitKey(key)
		return ok && parsed.channelID == channelID && parsed.keyID == retiredKeyID
	}
	circuitProbeStreak.Range(func(key, _ any) bool {
		if keyString, ok := key.(string); ok && matches(keyString) {
			circuitProbeStreak.Delete(key)
		}
		return true
	})
	circuitProbeTraffic.Range(func(key, _ any) bool {
		if keyString, ok := key.(string); ok && matches(keyString) {
			circuitProbeTraffic.Delete(key)
		}
		return true
	})
	scheduler := circuitProbe
	scheduler.mu.Lock()
	for key := range scheduler.entries {
		if matches(key) {
			delete(scheduler.entries, key)
			delete(scheduler.trips, key)
		}
	}
	for key := range scheduler.waits {
		if matches(key) {
			delete(scheduler.waits, key)
		}
	}
	scheduler.mu.Unlock()
}

func tagRuntimeAggregateOwner(channelID int, modelName string, key model.ChannelKey) {
	if owner, ok := credentialFromKey(key); ok {
		runtimeAggregateOwners.Store(runtimeKey(channelID, 0, modelName), owner)
	}
}

func tagProtectionOwner(channelID int, key model.ChannelKey, previousSeq uint64, hadPrevious bool) {
	owner, ok := credentialFromKey(key)
	if !ok {
		return
	}
	protection.RLock()
	p, exists := protection.rows[channelID]
	protection.RUnlock()
	if !exists {
		return
	}
	if !hadPrevious || p.seq != previousSeq {
		protectionOwners.Store(channelID, protectionOwnership{owner: owner, seq: p.seq})
	}
}

func applyHoldScopedObservedLocked(channelID int, key model.ChannelKey, keyID int, modelName, scope string, cooldown time.Duration, rule, endpoint, capability string) bool {
	if cooldown <= 0 {
		return false
	}
	var holdKeyString string
	switch scope {
	case model.CircuitRuleScopeModel:
		holdKeyString = holdKey(channelID, keyID, modelName)
	case model.CircuitRuleScopeKey:
		holdKeyString = holdKey(channelID, keyID, holdAnyModel)
	case model.CircuitRuleScopeChannel:
		holdKeyString = holdKey(channelID, 0, holdAnyModel)
	default:
		return false
	}
	var previousSeq uint64
	if current, ok := globalHolds.Load(holdKeyString); ok {
		previousSeq = current.(holdEntry).writeSeq
	}
	ApplyHoldScoped(channelID, keyID, modelName, scope, cooldown, rule, endpoint, capability)
	current, ok := globalHolds.Load(holdKeyString)
	if !ok {
		return false
	}
	entry := current.(holdEntry)
	if entry.writeSeq != previousSeq {
		if owner, ok := credentialFromKey(key); ok {
			holdOwners.Store(holdKeyString, holdOwnership{owner: owner, writeSeq: entry.writeSeq})
		}
	}
	return true
}

func applyErrorRulesObservedLocked(channelID int, key model.ChannelKey, keyID int, modelName string, statusCode int, errText, endpoint, capability string) string {
	rules := currentCircuitRules()
	if len(rules) == 0 {
		return ""
	}
	lower := strings.ToLower(errText)
	for _, rule := range rules {
		if !rule.Match(statusCode, lower) {
			continue
		}
		applyHoldScopedObservedLocked(channelID, key, keyID, modelName, rule.Scope,
			time.Duration(rule.CooldownSeconds)*time.Second, rule.Name, endpoint, capability)
		return rule.Name
	}
	return ""
}

// RecordObservedFailureHealth applies the bypass-path health side effects only
// while the observed key generation is still current, all inside one commit
// boundary. No post-check broad reset is needed or allowed.
func RecordObservedFailureHealth(channelID int, key model.ChannelKey, modelName string, statusCode int, duration, retryAfter time.Duration, errText string) bool {
	if channelID <= 0 {
		return false
	}
	unlock := op.LockChannelCredentialCommit()
	defer unlock()
	if !observedKeyIsCurrent(key) {
		return false
	}
	RecordRuntimeFailure(channelID, key.ID, modelName, statusCode, duration, retryAfter)
	tagRuntimeAggregateOwner(channelID, modelName, key)
	RecordFailureWithStatus(channelID, key.ID, modelName, statusCode)
	applyErrorRulesObservedLocked(channelID, key, key.ID, modelName, statusCode, errText, "", "")
	return true
}

// ApplyCircuitErrorRulesObserved applies operator error rules (holds) for the
// observed key only while that generation is live.
func ApplyCircuitErrorRulesObserved(channelID int, key model.ChannelKey, modelName string, statusCode int, errText, endpoint, capability string) (string, bool) {
	if channelID <= 0 {
		return "", false
	}
	unlock := op.LockChannelCredentialCommit()
	defer unlock()
	if !observedKeyIsCurrent(key) {
		return "", false
	}
	return applyErrorRulesObservedLocked(channelID, key, key.ID, modelName, statusCode, errText, endpoint, capability), true
}

// ApplyHoldScopedObserved installs an operator hold for the observed key only
// while that generation is live. The hold records its owning key generation so
// rotation can retire a wildcard hold without touching live sibling keys.
func ApplyHoldScopedObserved(channelID int, key model.ChannelKey, keyID int, modelName, scope string, cooldown time.Duration, rule, endpoint, capability string) bool {
	if channelID <= 0 || cooldown <= 0 {
		return false
	}
	unlock := op.LockChannelCredentialCommit()
	defer unlock()
	if !observedKeyIsCurrent(key) {
		return false
	}
	return applyHoldScopedObservedLocked(channelID, key, keyID, modelName, scope, cooldown, rule, endpoint, capability)
}

func snapshotProtectionSeq(channelID int) (uint64, bool) {
	protection.RLock()
	defer protection.RUnlock()
	p, ok := protection.rows[channelID]
	return p.seq, ok
}

// RecordProtectedFailureObserved is the generation-fenced form of
// RecordProtectedFailure used by relay protection writes.
func RecordProtectedFailureObserved(t CircuitProbeTarget, apiKeyID int, session string, status int, retryAfter, elapsed time.Duration, gentle, outage bool, capSeconds int, key model.ChannelKey) bool {
	unlock := op.LockChannelCredentialCommit()
	defer unlock()
	if !observedKeyIsCurrent(key) {
		return false
	}
	prevSeq, hadPrev := snapshotProtectionSeq(t.ChannelID)
	RecordProtectedFailure(t, apiKeyID, session, status, retryAfter, elapsed, gentle, outage, capSeconds)
	tagProtectionOwner(t.ChannelID, key, prevSeq, hadPrev)
	tagRuntimeAggregateOwner(t.ChannelID, t.Model, key)
	return true
}

// RecordGentleBusyFailureObserved is the generation-fenced form of
// RecordGentleBusyFailure used by relay protection writes.
func RecordGentleBusyFailureObserved(t CircuitProbeTarget, apiKeyID int, session string, elapsed time.Duration, capSeconds int, key model.ChannelKey) bool {
	unlock := op.LockChannelCredentialCommit()
	defer unlock()
	if !observedKeyIsCurrent(key) {
		return false
	}
	prevSeq, hadPrev := snapshotProtectionSeq(t.ChannelID)
	RecordGentleBusyFailure(t, apiKeyID, session, elapsed, capSeconds)
	tagProtectionOwner(t.ChannelID, key, prevSeq, hadPrev)
	tagRuntimeAggregateOwner(t.ChannelID, t.Model, key)
	return true
}

// RecordObservedSuccess applies success health only if the observed key
// generation is still live, so a late old-key 2xx cannot clear a replacement
// generation's protection.
func RecordObservedSuccess(channelID, keyID int, modelName, endpoint, capability string, metrics AttemptRuntimeMetrics, apiKeyID int, session string, key model.ChannelKey) bool {
	unlock := op.LockChannelCredentialCommit()
	defer unlock()
	if !observedKeyIsCurrent(key) {
		return false
	}
	RecordRuntimeSuccess(channelID, keyID, modelName, metrics)
	RecordProtectedSuccess(channelID, keyID, modelName, endpoint, capability, apiKeyID, session)
	protectionOwners.Delete(channelID)
	runtimeAggregateOwners.Delete(runtimeKey(channelID, 0, modelName))
	return true
}

// resetGenerationMetadata drops ownership metadata for state cleared by
// ResetScoped so later rotations cannot match stale owners.
func resetGenerationMetadata(channelID, keyID int, modelName string) {
	matches := func(key string) bool {
		parsed, ok := parseCircuitKey(key)
		return ok && parsed.channelID == channelID && (keyID <= 0 || parsed.keyID == keyID) &&
			(modelName == "" || parsed.model == modelName)
	}
	holdOwners.Range(func(key, _ any) bool {
		if keyString, ok := key.(string); ok && matches(keyString) {
			holdOwners.Delete(key)
		}
		return true
	})
	protection.RLock()
	_, protectionExists := protection.rows[channelID]
	protection.RUnlock()
	if !protectionExists {
		protectionOwners.Delete(channelID)
	}
	if keyID <= 0 {
		runtimeAggregateOwners.Range(func(key, _ any) bool {
			keyString, ok := key.(string)
			if !ok {
				return true
			}
			parsed, ok := parseCircuitKey(keyString)
			if ok && parsed.channelID == channelID && (modelName == "" || parsed.model == modelName) {
				runtimeAggregateOwners.Delete(key)
			}
			return true
		})
	}
}
