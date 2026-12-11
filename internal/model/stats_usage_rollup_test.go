package model

import "testing"

// stats_keep_period：默认 0（永久）；0..36500 通过，负数 / 超上限 / 非整数拒绝。
func TestStatsKeepPeriodValidation(t *testing.T) {
	seeded := ""
	for _, s := range DefaultSettings() {
		if s.Key == SettingKeyStatsKeepPeriod {
			seeded = s.Value
		}
	}
	if seeded != "0" {
		t.Fatalf("DefaultSettings %s = %q, want \"0\"", SettingKeyStatsKeepPeriod, seeded)
	}
	for _, value := range []string{"0", "30", "36500"} {
		if err := (&Setting{Key: SettingKeyStatsKeepPeriod, Value: value}).Validate(); err != nil {
			t.Fatalf("%s=%q rejected: %v", SettingKeyStatsKeepPeriod, value, err)
		}
	}
	for _, value := range []string{"-1", "36501", "abc", ""} {
		if err := (&Setting{Key: SettingKeyStatsKeepPeriod, Value: value}).Validate(); err == nil {
			t.Fatalf("%s=%q accepted, want an error", SettingKeyStatsKeepPeriod, value)
		}
	}
}
