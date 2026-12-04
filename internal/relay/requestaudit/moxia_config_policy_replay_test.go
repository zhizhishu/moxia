package requestaudit

import (
	"os"
	"testing"
)

// 重发拦截表的容量开关（方案 B 车道 A）：MOXIA_POLICY_REPLAY_MAX_ENTRIES 主名，
// OCTOPUS_POLICY_REPLAY_MAX_ENTRIES 旧名兼容；主名显式设空时不回落到旧名。

func clearPolicyReplayEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"MOXIA_POLICY_REPLAY_MAX_ENTRIES", "OCTOPUS_POLICY_REPLAY_MAX_ENTRIES"} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
}

func TestPolicyReplayMaxEntriesEnvPrimaryLegacyAndExplicitEmpty(t *testing.T) {
	cases := []struct {
		name    string
		moxia   *string
		octopus *string
		want    int
	}{
		{name: "no usable value keeps the default", want: policyReplayDefaultMaxEntries},
		{name: "primary wins", moxia: strPtrValue("2"), octopus: strPtrValue("9"), want: 2},
		{name: "legacy still honoured", octopus: strPtrValue("3"), want: 3},
		{name: "explicit empty primary keeps the default", moxia: strPtrValue(""), octopus: strPtrValue("9"), want: policyReplayDefaultMaxEntries},
		{name: "invalid primary keeps the default", moxia: strPtrValue("invalid"), want: policyReplayDefaultMaxEntries},
		{name: "non-positive primary keeps the default", moxia: strPtrValue("0"), want: policyReplayDefaultMaxEntries},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearPolicyReplayEnv(t)
			if tc.moxia != nil {
				t.Setenv("MOXIA_POLICY_REPLAY_MAX_ENTRIES", *tc.moxia)
			}
			if tc.octopus != nil {
				t.Setenv("OCTOPUS_POLICY_REPLAY_MAX_ENTRIES", *tc.octopus)
			}
			if got := NewPolicyReplayStore().maxEntries; got != tc.want {
				t.Fatalf("maxEntries: got %d want %d", got, tc.want)
			}
		})
	}
}

func strPtrValue(value string) *string { return &value }
