package relay

import (
	"net/http"
	"testing"
	"time"
)

func cleanupScopedDebugGrant(t *testing.T, apiKeyID int) {
	t.Helper()
	_, _ = DisableScopedDebugGrant(apiKeyID)
	t.Cleanup(func() { _, _ = DisableScopedDebugGrant(apiKeyID) })
}

func waitScopedDebugInactive(t *testing.T, apiKeyID int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for scopedDebugCaptureActive(apiKeyID) {
		if time.Now().After(deadline) {
			t.Fatalf("scoped debug grant %d did not expire", apiKeyID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestScopedDebugGrantActivatesOnlyExplicitKeyAndDisablesEarly(t *testing.T) {
	const (
		keyID   = 4242
		otherID = 4243
	)
	cleanupScopedDebugGrant(t, keyID)
	cleanupScopedDebugGrant(t, otherID)

	for _, bad := range []int{0, -1, -99} {
		if _, err := EnableScopedDebugGrant(bad, time.Minute); err == nil {
			t.Fatalf("EnableScopedDebugGrant(%d) accepted invalid id", bad)
		}
		if _, err := DisableScopedDebugGrant(bad); err == nil {
			t.Fatalf("DisableScopedDebugGrant(%d) accepted invalid id", bad)
		}
	}
	for _, ttl := range []time.Duration{0, -time.Second} {
		if _, err := EnableScopedDebugGrant(keyID, ttl); err == nil {
			t.Fatalf("EnableScopedDebugGrant accepted invalid ttl %s", ttl)
		}
	}
	if scopedDebugCaptureActive(keyID) {
		t.Fatal("invalid grant attempts must not activate capture")
	}

	before := time.Now()
	grant, err := EnableScopedDebugGrant(keyID, 2*time.Minute)
	if err != nil {
		t.Fatalf("EnableScopedDebugGrant: %v", err)
	}
	if grant.APIKeyID != keyID || grant.EnabledAt.Before(before) || !grant.ExpiresAt.After(grant.EnabledAt) {
		t.Fatalf("unexpected grant: %+v", grant)
	}
	if !scopedDebugCaptureActive(keyID) {
		t.Fatal("granted key id must be active")
	}
	for _, other := range []int{0, 1, keyID - 1, otherID, keyID + 1, -keyID} {
		if scopedDebugCaptureActive(other) {
			t.Fatalf("only the granted key id may be active, got %d", other)
		}
	}

	inbound := http.Header{
		"Authorization":     {"Bearer scoped-admin-grant-secret"},
		"Anthropic-Version": {"2023-06-01"},
	}
	enabled := NewRelayMetrics(keyID, 1, "", "m", nil)
	enabled.enableDebugCapture(inbound)
	if enabled.debug == nil || !enabled.debug.scoped {
		t.Fatal("granted key id must attach the existing scoped safe recorder")
	}
	other := NewRelayMetrics(otherID, 1, "", "m", nil)
	other.enableDebugCapture(inbound)
	if other.debug == nil || !other.debug.failuresOnly || other.debug.scoped {
		t.Fatal("non-granted key id must stay failure-only")
	}

	grants := ListScopedDebugGrants()
	if len(grants) != 1 || grants[0].APIKeyID != keyID {
		t.Fatalf("unexpected grants snapshot: %+v", grants)
	}

	disabled, err := DisableScopedDebugGrant(keyID)
	if err != nil || !disabled {
		t.Fatalf("DisableScopedDebugGrant: disabled=%t err=%v", disabled, err)
	}
	if scopedDebugCaptureActive(keyID) {
		t.Fatal("disabled grant must stop capture")
	}
	if disabled, err := DisableScopedDebugGrant(keyID); err != nil || disabled {
		t.Fatalf("second disable must be idempotent: disabled=%t err=%v", disabled, err)
	}
	after := NewRelayMetrics(keyID, 1, "", "m", nil)
	after.enableDebugCapture(inbound)
	if after.debug == nil || !after.debug.failuresOnly || after.debug.scoped {
		t.Fatal("disabled grant must return to failure-only observation")
	}
	if grants := ListScopedDebugGrants(); len(grants) != 0 {
		t.Fatalf("disabled grant still listed: %+v", grants)
	}
}

func TestScopedDebugGrantExpiresAndRefreshesWindow(t *testing.T) {
	const keyID = 4244
	cleanupScopedDebugGrant(t, keyID)

	if _, err := EnableScopedDebugGrant(keyID, 60*time.Millisecond); err != nil {
		t.Fatalf("enable short grant: %v", err)
	}
	if !scopedDebugCaptureActive(keyID) {
		t.Fatal("short grant should start active")
	}
	waitScopedDebugInactive(t, keyID)
	if disabled, err := DisableScopedDebugGrant(keyID); err != nil || disabled {
		t.Fatalf("expired grant disable: disabled=%t err=%v", disabled, err)
	}
	if grants := ListScopedDebugGrants(); len(grants) != 0 {
		t.Fatalf("expired grant still listed: %+v", grants)
	}

	first, err := EnableScopedDebugGrant(keyID, time.Hour)
	if err != nil {
		t.Fatalf("first enable: %v", err)
	}
	second, err := EnableScopedDebugGrant(keyID, 2*time.Hour)
	if err != nil {
		t.Fatalf("second enable: %v", err)
	}
	if !second.ExpiresAt.After(first.ExpiresAt) {
		t.Fatalf("re-enable must refresh the expiry window: first=%v second=%v", first.ExpiresAt, second.ExpiresAt)
	}
	if !scopedDebugCaptureActive(keyID) {
		t.Fatal("refreshed grant must be active")
	}
	grants := ListScopedDebugGrants()
	if len(grants) != 1 || grants[0].APIKeyID != keyID || !grants[0].ExpiresAt.Equal(second.ExpiresAt) {
		t.Fatalf("unexpected refreshed grants: %+v", grants)
	}
}
