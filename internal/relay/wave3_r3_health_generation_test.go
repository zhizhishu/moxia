package relay

import (
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestWave3R3OldFailureBeforeRotationRetiredAndStaleCallbackRefused(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-r3-old-failure-model"
	ch := dbmodel.Channel{
		Name: "wave3-r3-old-failure", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-r3-old-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || loaded == nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	up503 := newUpstreamError(503, []byte(`{"error":{"message":"temporarily busy"}}`))
	for range 10 {
		recordObservedFailureHealth(ch.ID, oldKey, modelName, 503, time.Second, up503)
	}
	oldHold := errorjudge.Decision{
		RuleID: "custom.r3_old_channel", ChannelEffect: errorjudge.EffectCooldownChannel,
		Cooldown: time.Hour, Reason: "old generation channel hold",
	}
	applyErrorDecisionEffects(oldHold, ch.ID, oldKey.ID, modelName, "chat", "", oldKey, false)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, oldKey.ID, modelName, "chat", ""); !tripped {
		t.Fatal("precondition: old failure did not trip old generation")
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, oldKey.ID, "other-model", "chat", ""); !tripped {
		t.Fatal("precondition: old channel-scope hold did not cover other model")
	}

	rev := loaded.ConfigRevision
	nextMaterial := "wave3-r3-new-B"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key: %v", err)
	}
	newKey := rotated.Keys[0]
	if newKey.CredentialGeneration == oldKey.CredentialGeneration || newKey.ChannelKey != nextMaterial {
		t.Fatalf("rotation did not advance generation: old=%+v new=%+v", oldKey, newKey)
	}
	// Rotation must retire the old generation's breaker, runtime cooldown and
	// channel-scope wildcard hold.
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); tripped {
		t.Fatal("old generation breaker leaked across rotation")
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, "other-model", "chat", ""); tripped {
		t.Fatal("old channel-scope wildcard hold leaked across rotation")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.RequestFailed != 0 || snap.CooldownRemainingMs != 0 {
		t.Fatalf("old generation runtime cooldown leaked across rotation: %+v", snap)
	}
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); tripped {
		t.Fatal("old generation unscoped breaker leaked across rotation")
	}

	// New generation builds its own legitimate protection.
	up429 := newUpstreamError(429, []byte(`{"error":{"message":"rate limited"}}`))
	recordObservedProtection(rotated, newKey.ID, 1, "new-session", modelName, "chat", "", 429, up429, time.Second, newKey)
	newDecision := errorjudge.Decision{
		RuleID: "custom.r3_new_model", ChannelEffect: errorjudge.EffectCooldownModel,
		Cooldown: 30 * time.Minute, Reason: "new generation model hold",
	}
	applyErrorDecisionEffects(newDecision, ch.ID, newKey.ID, modelName, "chat", "", newKey, false)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); !tripped {
		t.Fatal("precondition: new generation hold not applied")
	}
	newSnap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName)
	if newSnap.RequestFailed == 0 || newSnap.CooldownRemainingMs <= 0 {
		t.Fatalf("precondition: new generation runtime protection missing: %+v", newSnap)
	}

	// Late old-generation callbacks (failure + wildcard hold + success) must be
	// refused at the commit boundary and must not clear the new protection.
	recordObservedFailureHealth(ch.ID, oldKey, modelName, 503, time.Second, up503)
	applyErrorDecisionEffects(oldHold, ch.ID, oldKey.ID, modelName, "chat", "", oldKey, false)
	balancer.RecordObservedSuccess(ch.ID, oldKey.ID, modelName, "chat", "", balancer.AttemptRuntimeMetrics{
		Duration: time.Second, OutputTokens: 10, Stream: true,
	}, 1, "new-session", oldKey)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); !tripped {
		t.Fatal("late old callback cleared new generation hold")
	}
	afterSnap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName)
	if afterSnap.RequestFailed != newSnap.RequestFailed || afterSnap.CooldownRemainingMs <= 0 {
		t.Fatalf("late old callback cleared new generation runtime protection: before=%+v after=%+v", newSnap, afterSnap)
	}
}

func TestWave3R3LateOldSuccessCannotClearNewGenerationProtection(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-r3-late-success-model"
	ch := dbmodel.Channel{
		Name: "wave3-r3-late-success", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-r3-success-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	rev := loaded.ConfigRevision
	nextMaterial := "wave3-r3-success-B"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key: %v", err)
	}
	newKey := rotated.Keys[0]
	up429 := newUpstreamError(429, []byte(`{"error":{"message":"rate limited"}}`))
	recordObservedProtection(rotated, newKey.ID, 1, "live-session", modelName, "chat", "", 429, up429, time.Second, newKey)
	for range 10 {
		recordObservedFailureHealth(ch.ID, newKey, modelName, 429, time.Second, up429)
	}
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); !tripped {
		t.Fatal("precondition: new generation breaker not tripped")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.CooldownRemainingMs <= 0 {
		t.Fatalf("precondition: new generation cooldown missing: %+v", snap)
	}

	// A late 2xx from the retired key must not clear the replacement's breaker or
	// cooldown (sequential and race-winner success share this observed entry).
	balancer.RecordObservedSuccess(ch.ID, oldKey.ID, modelName, "", "", balancer.AttemptRuntimeMetrics{
		Duration: time.Second, OutputTokens: 10, Stream: true,
	}, 1, "live-session", oldKey)
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); !tripped {
		t.Fatal("late old-key success cleared new generation breaker")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.CooldownRemainingMs <= 0 || snap.RequestFailed == 0 {
		t.Fatalf("late old-key success cleared new generation cooldown: %+v", snap)
	}

	// Positive control: the live generation's own success still clears protection.
	balancer.RecordObservedSuccess(ch.ID, newKey.ID, modelName, "", "", balancer.AttemptRuntimeMetrics{
		Duration: time.Second, OutputTokens: 10, Stream: true,
	}, 1, "live-session", newKey)
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); tripped {
		t.Fatal("live generation success did not clear breaker")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.CooldownRemainingMs != 0 {
		t.Fatalf("live generation success did not clear cooldown: %+v", snap)
	}
}

func TestWave3R3RotationPreservesSiblingKeyProtection(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-r3-sibling-model"
	ch := dbmodel.Channel{
		Name: "wave3-r3-sibling", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{
			{Enabled: true, ChannelKey: "wave3-r3-sibling-A"},
			{Enabled: true, ChannelKey: "wave3-r3-sibling-B"},
		},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 2 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	keyA, keyB := loaded.Keys[0], loaded.Keys[1]

	// K2 (sibling, untouched by rotation) has legitimate key-scope hold + runtime protection.
	siblingHold := errorjudge.Decision{
		RuleID: "custom.r3_sibling_key", KeyEffect: errorjudge.EffectCooldownKey,
		Cooldown: time.Hour, Reason: "sibling key hold",
	}
	applyErrorDecisionEffects(siblingHold, ch.ID, keyB.ID, modelName, "chat", "", keyB, false)
	up429 := newUpstreamError(429, []byte(`{"error":{"message":"rate limited"}}`))
	recordObservedProtection(loaded, keyB.ID, 2, "sibling-session", modelName, "chat", "", 429, up429, time.Second, keyB)
	// K1 (rotated) owns a channel-scope hold that must be retired with its generation.
	oldChannelHold := errorjudge.Decision{
		RuleID: "custom.r3_k1_channel", ChannelEffect: errorjudge.EffectCooldownChannel,
		Cooldown: time.Hour, Reason: "k1 channel hold",
	}
	applyErrorDecisionEffects(oldChannelHold, ch.ID, keyA.ID, modelName, "chat", "", keyA, false)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, keyB.ID, modelName, "chat", ""); !tripped {
		t.Fatal("precondition: sibling protection missing")
	}

	rev := loaded.ConfigRevision
	nextMaterial := "wave3-r3-sibling-A2"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: keyA.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key A: %v", err)
	}
	var newA, liveB dbmodel.ChannelKey
	for _, key := range rotated.Keys {
		if key.ID == keyA.ID {
			newA = key
		}
		if key.ID == keyB.ID {
			liveB = key
		}
	}
	if newA.CredentialGeneration == keyA.CredentialGeneration || liveB.CredentialGeneration != keyB.CredentialGeneration {
		t.Fatalf("unexpected generations after sibling rotation: newA=%+v liveB=%+v", newA, liveB)
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, keyB.ID, modelName, "chat", ""); !tripped {
		t.Fatal("rotating sibling key cleared the untouched sibling key's hold")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, keyB.ID, modelName); snap.RequestFailed == 0 || snap.CooldownRemainingMs <= 0 {
		t.Fatalf("rotating sibling key cleared the untouched sibling key's runtime protection: %+v", snap)
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newA.ID, modelName, "chat", ""); tripped {
		t.Fatal("old channel-scope wildcard hold leaked to the rotated key's new generation")
	}
}

func TestWave3R3WildcardHoldFromBypassRuleDoesNotLeakAcrossGeneration(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-r3-wildcard-model"
	rules := `[
		{"name":"r3-channel","keywords":["r3-channel-hold"],"scope":"channel","cooldown_seconds":3600},
		{"name":"r3-key","keywords":["r3-key-hold"],"scope":"key","cooldown_seconds":1800}
	]`
	if err := op.SettingSetString(dbmodel.SettingKeyCircuitBreakerErrorRules, rules); err != nil {
		t.Fatalf("set circuit rules: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyCircuitBreakerErrorRules, "[]") })

	ch := dbmodel.Channel{
		Name: "wave3-r3-wildcard", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-r3-wildcard-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	upChan := newUpstreamError(503, []byte(`{"error":{"message":"r3-channel-hold"}}`))
	recordObservedFailureHealth(ch.ID, oldKey, modelName, 503, time.Second, upChan)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, oldKey.ID, "other-model", "chat", ""); !tripped {
		t.Fatal("precondition: bypass channel-scope wildcard hold not installed")
	}

	rev := loaded.ConfigRevision
	nextMaterial := "wave3-r3-wildcard-B"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key: %v", err)
	}
	newKey := rotated.Keys[0]
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, "other-model", "chat", ""); tripped {
		t.Fatal("old bypass channel-scope wildcard hold leaked to new generation")
	}
	if views := balancer.ListChannelCircuits(ch.ID); len(views) != 0 {
		t.Fatalf("old wildcard holds survived rotation: %+v", views)
	}

	// New generation installs its own wildcard hold; late old callback must not
	// extend/replace it and old success must not clear it.
	upKey := newUpstreamError(503, []byte(`{"error":{"message":"r3-key-hold"}}`))
	recordObservedFailureHealth(ch.ID, newKey, modelName, 503, time.Second, upKey)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, "other-model", "chat", ""); !tripped {
		t.Fatal("new generation key-scope hold was not applied")
	}
	recordObservedFailureHealth(ch.ID, oldKey, modelName, 503, time.Second, upChan)
	balancer.RecordObservedSuccess(ch.ID, oldKey.ID, modelName, "chat", "", balancer.AttemptRuntimeMetrics{
		Duration: time.Second, OutputTokens: 10, Stream: true,
	}, 1, "session", oldKey)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, "other-model", "chat", ""); !tripped {
		t.Fatal("late old callback cleared new generation wildcard hold")
	}
}

func TestWave3R3LegacyRotatedHookDoesNotClearNewGenerationProtection(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-r3-legacy-hook-model"
	ch := dbmodel.Channel{
		Name: "wave3-r3-legacy-hook", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-r3-hook-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	rev := loaded.ConfigRevision
	nextMaterial := "wave3-r3-hook-B"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key: %v", err)
	}
	newKey := rotated.Keys[0]
	hold := errorjudge.Decision{
		RuleID: "custom.r3_hook_new", ChannelEffect: errorjudge.EffectCooldownModel,
		Cooldown: 20 * time.Minute, Reason: "new generation protection",
	}
	applyErrorDecisionEffects(hold, ch.ID, newKey.ID, modelName, "chat", "", newKey, false)
	// ChannelUpdate still invokes this legacy hook after publication; it must not
	// blindly ResetScoped over the new generation's freshly written protection.
	op.ChannelCredentialRotatedHook(ch.ID, []int{newKey.ID})
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); !tripped {
		t.Fatal("legacy post-publish hook cleared new generation protection")
	}
}

func TestWave3R3LegacyWildcardHoldRetiredOnRotation(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-r3-legacy-wildcard-model"
	ch := dbmodel.Channel{
		Name: "wave3-r3-legacy-wildcard", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-r3-legacy-wildcard-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	balancer.ApplyHold(ch.ID, oldKey.ID, modelName, dbmodel.CircuitRuleScopeChannel, time.Hour, "legacy-channel-hold")
	rev := loaded.ConfigRevision
	nextMaterial := "wave3-r3-legacy-wildcard-B"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key: %v", err)
	}
	newKey := rotated.Keys[0]
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); tripped {
		t.Fatal("legacy channel-scope wildcard hold leaked across rotation")
	}
	if views := balancer.ListChannelCircuits(ch.ID); len(views) != 0 {
		t.Fatalf("legacy wildcard hold survived rotation: %+v", views)
	}
}

func TestWave3R3HealthCommitBoundarySerializesWithRotation(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-r3-boundary-model"
	ch := dbmodel.Channel{
		Name: "wave3-r3-boundary", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-r3-boundary-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	up503 := newUpstreamError(503, []byte(`{"error":{"message":"temporarily busy"}}`))

	// Hold the shared commit boundary: the old failure callback cannot pass its
	// generation check/write while a rotation publication is pending either.
	unlock := op.LockChannelCredentialCommit()
	oldDone := make(chan struct{})
	go func() {
		recordObservedFailureHealth(ch.ID, oldKey, modelName, 503, time.Second, up503)
		close(oldDone)
	}()
	rev := loaded.ConfigRevision
	nextMaterial := "wave3-r3-boundary-B"
	rotateDone := make(chan error, 1)
	go func() {
		_, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
			ID: ch.ID, ExpectedRevision: &rev,
			KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
		}, ctx)
		rotateDone <- err
	}()
	select {
	case <-oldDone:
		unlock()
		t.Fatal("old health write bypassed the credential commit boundary")
	case <-rotateDone:
		unlock()
		t.Fatal("rotation bypassed the credential commit boundary")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case <-oldDone:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog: old health callback did not finish")
	}
	if err := <-rotateDone; err != nil {
		t.Fatalf("rotation failed: %v", err)
	}
	rotated, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(rotated.Keys) != 1 {
		t.Fatalf("reload rotated channel: %v %#v", err, rotated)
	}
	newKey := rotated.Keys[0]
	if newKey.ChannelKey != nextMaterial || newKey.CredentialGeneration == oldKey.CredentialGeneration {
		t.Fatalf("rotation did not publish new generation: %+v", newKey)
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); tripped {
		t.Fatal("old failure interleaved across rotation boundary")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.RequestFailed != 0 || snap.CooldownRemainingMs != 0 {
		t.Fatalf("old failure interleaved into new generation runtime: %+v", snap)
	}
}
