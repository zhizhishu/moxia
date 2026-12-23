package model

import "testing"

// 实时页终态保留设置：默认 45，合法 [30,60]；越界/非法整数在写接口被拒绝，
// 运行期读到脏值则收敛回区间（显示层不该因为一个坏值整个不可用）。
func TestRelayLiveFinishedRetentionSetting(t *testing.T) {
	if DefaultRelayLiveFinishedRetentionSeconds != 45 {
		t.Fatalf("default retention = %d, want 45", DefaultRelayLiveFinishedRetentionSeconds)
	}

	for _, tc := range []struct {
		value      string
		wantValid  bool
		wantNormal int
	}{
		{"30", true, 30},
		{"45", true, 45},
		{"60", true, 60},
		{"29", false, 30},
		{"61", false, 60},
		{"0", false, 30},
		{"", false, DefaultRelayLiveFinishedRetentionSeconds},
		{"abc", false, DefaultRelayLiveFinishedRetentionSeconds},
		{"45.0", false, DefaultRelayLiveFinishedRetentionSeconds},
		{" 45 ", true, 45},
	} {
		t.Run(tc.value, func(t *testing.T) {
			err := ValidateRelayLiveFinishedRetention(tc.value)
			if tc.wantValid && err != nil {
				t.Fatalf("Validate(%q) = %v, want nil", tc.value, err)
			}
			if !tc.wantValid && err == nil {
				t.Fatalf("Validate(%q) accepted an out-of-range value", tc.value)
			}
			if got := NormalizeRelayLiveFinishedRetentionSeconds(tc.value); got != tc.wantNormal {
				t.Fatalf("Normalize(%q) = %d, want %d", tc.value, got, tc.wantNormal)
			}
		})
	}
}

// 默认设置必须真的把这一行种下去（零迁移靠它），并且种子值本身要过校验。
func TestRelayLiveFinishedRetentionIsSeededAndValid(t *testing.T) {
	var seeded Setting
	found := false
	for _, setting := range DefaultSettings() {
		if setting.Key == SettingKeyRelayLiveFinishedRetentionSec {
			seeded = setting
			found = true
			break
		}
	}
	if !found {
		t.Fatal("relay_live_finished_retention_seconds is missing from DefaultSettings")
	}
	if seeded.Value != "45" {
		t.Fatalf("seeded retention = %q, want 45", seeded.Value)
	}
	if err := seeded.Validate(); err != nil {
		t.Fatalf("seeded value fails validation: %v", err)
	}
}
