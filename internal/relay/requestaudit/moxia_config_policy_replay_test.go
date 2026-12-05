package requestaudit

import (
	"os"
	"testing"
)

// 重发拦截表的容量开关（Route B 纯血 Moxia）：只认 MOXIA_POLICY_REPLAY_MAX_ENTRIES
// 这一个键，旧名已退役（不回落、不再有 Legacy 语义）。

func clearPolicyReplayEnv(t *testing.T) {
	t.Helper()
	t.Setenv("MOXIA_POLICY_REPLAY_MAX_ENTRIES", "")
	_ = os.Unsetenv("MOXIA_POLICY_REPLAY_MAX_ENTRIES")
}

func TestPolicyReplayMaxEntriesEnvPrimaryAndExplicitEmpty(t *testing.T) {
	cases := []struct {
		name  string
		moxia *string
		want  int
	}{
		{name: "no usable value keeps the default", want: policyReplayDefaultMaxEntries},
		{name: "moxia name applies", moxia: strPtrValue("2"), want: 2},
		{name: "explicit empty keeps the default", moxia: strPtrValue(""), want: policyReplayDefaultMaxEntries},
		{name: "invalid keeps the default", moxia: strPtrValue("invalid"), want: policyReplayDefaultMaxEntries},
		{name: "non-positive keeps the default", moxia: strPtrValue("0"), want: policyReplayDefaultMaxEntries},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearPolicyReplayEnv(t)
			if tc.moxia != nil {
				t.Setenv("MOXIA_POLICY_REPLAY_MAX_ENTRIES", *tc.moxia)
			}
			if got := NewPolicyReplayStore().maxEntries; got != tc.want {
				t.Fatalf("maxEntries: got %d want %d", got, tc.want)
			}
		})
	}
}

func strPtrValue(value string) *string { return &value }
