package model

import "testing"

// redact_audit_keep_days：默认 7；0..90 通过，负数 / 超上限 / 非整数拒绝。
func TestRedactAuditKeepDaysValidation(t *testing.T) {
	seeded := ""
	for _, s := range DefaultSettings() {
		if s.Key == SettingKeyRedactAuditKeepDays {
			seeded = s.Value
		}
	}
	if seeded != "7" {
		t.Fatalf("DefaultSettings %s = %q, want \"7\"", SettingKeyRedactAuditKeepDays, seeded)
	}
	for _, value := range []string{"0", "7", "90"} {
		if err := (&Setting{Key: SettingKeyRedactAuditKeepDays, Value: value}).Validate(); err != nil {
			t.Fatalf("%s=%q rejected: %v", SettingKeyRedactAuditKeepDays, value, err)
		}
	}
	for _, value := range []string{"-1", "91", "abc", ""} {
		if err := (&Setting{Key: SettingKeyRedactAuditKeepDays, Value: value}).Validate(); err == nil {
			t.Fatalf("%s=%q accepted, want an error", SettingKeyRedactAuditKeepDays, value)
		}
	}
}
