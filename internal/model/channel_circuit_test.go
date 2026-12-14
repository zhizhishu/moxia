package model

import "testing"

func TestCircuitProtectionLegacyAndPatch(t *testing.T) {
	ch := Channel{DisableCircuitBreaker: true}
	if err := ch.NormalizeCircuitProtection(); err != nil || ch.CircuitMode != CircuitModeDirect {
		t.Fatalf("legacy disabled channel = %q (%v)", ch.CircuitMode, err)
	}
	disable, mode := false, CircuitModeGentle
	if err := ch.ApplyCircuitProtection(&ChannelUpdateRequest{DisableCircuitBreaker: &disable}); err != nil ||
		ch.CircuitMode != CircuitModeStandard || ch.DisableCircuitBreaker {
		t.Fatal("a legacy false update must select standard")
	}
	if err := ch.ApplyCircuitProtection(&ChannelUpdateRequest{CircuitMode: &mode, DisableCircuitBreaker: &disable}); err != nil ||
		ch.CircuitMode != mode || !ch.DisableCircuitBreaker {
		t.Fatal("an explicit gentle update takes precedence and disables hard breaking")
	}
	for _, sec := range []int{0, 120, 300, 900, -1, 121, 901} {
		err := ch.ApplyCircuitProtection(&ChannelUpdateRequest{MaxRestSeconds: &sec})
		valid := sec == 0 || sec == 120 || sec == 300 || sec == 900
		if (err == nil) != valid {
			t.Fatalf("max_rest_seconds=%d: %v", sec, err)
		}
	}
	ch = Channel{CircuitMode: "other"}
	if ch.NormalizeCircuitProtection() != ErrCircuitProtection {
		t.Fatal("unknown protection mode accepted")
	}
}
