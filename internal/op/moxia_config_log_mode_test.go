package op

import (
	"os"
	"testing"
)

// 运行日志级别的部署期开关（方案 B 车道 A）：只认 MOXIA_LOG_LEVEL，改名前的
// OCTOPUS_LOG_LEVEL 已不再读取（没有回落，也没有弃用提示）；主名「显式设成空」
// 就是「不指定」。

func clearLogModeEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"MOXIA_" + logModeEnvLevelSuffix, "OCTOPUS_" + logModeEnvLevelSuffix} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
}

func TestLogModeNormalLevelEnvPrimaryOnlyNoneAndExplicitEmpty(t *testing.T) {
	cases := []struct {
		name    string
		moxia   *string
		octopus *string
		want    string
	}{
		{name: "no usable value (unset or empty)", want: "warn"},
		{name: "primary wins even with a leftover legacy export", moxia: strPtr("debug"), octopus: strPtr("error"), want: "debug"},
		{name: "primary trimmed and lowercased", moxia: strPtr("  INFO "), want: "info"},
		{name: "legacy name is ignored", octopus: strPtr("debug"), want: "warn"},
		{name: "explicit empty primary keeps warn", moxia: strPtr(""), octopus: strPtr("debug"), want: "warn"},
		{name: "invalid primary keeps warn", moxia: strPtr("nonsense"), want: "warn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearLogModeEnv(t)
			if tc.moxia != nil {
				t.Setenv("MOXIA_"+logModeEnvLevelSuffix, *tc.moxia)
			}
			if tc.octopus != nil {
				t.Setenv("OCTOPUS_"+logModeEnvLevelSuffix, *tc.octopus)
			}
			if got := LogModeNormalLevel(); got != tc.want {
				t.Fatalf("LogModeNormalLevel: got %q want %q", got, tc.want)
			}
		})
	}
}

func strPtr(value string) *string { return &value }
