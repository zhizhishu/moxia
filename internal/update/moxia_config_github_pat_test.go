package update

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// github_pat 是**包级变量**，在包初始化时读环境变量（update/update.go）。测试进程里
// 改环境变量看不到差别，所以用子进程观察：
//
//   - MOXIA_GITHUB_PAT 生效；
//   - 改名前的 OCTOPUS_GITHUB_PAT 已不再读取，只设它等于没有 token；
//   - MOXIA_GITHUB_PAT 显式设成空串时就是「没有 token」（秘密类开关，这一条最要紧）；
//   - 都没设就是空串（匿名读公开接口）。

const patInitHelperEnv = "MOXIA_TEST_PAT_INIT_HELPER"

func TestGitHubPATInitHelper(t *testing.T) {
	if os.Getenv(patInitHelperEnv) != "1" {
		t.Skip("helper process only")
	}
	fmt.Printf("PAT=%q\n", github_pat)
}

// runPatInitChild 在子进程里跑一次包初始化并取回 github_pat。legacyPAT 只用来模拟
// 「运维还留着旧变量」的部署：它必须被无视。
func runPatInitChild(t *testing.T, moxia *string, legacyPAT *string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestGitHubPATInitHelper$")
	env := make([]string, 0, len(os.Environ())+3)
	for _, entry := range os.Environ() {
		switch {
		case strings.HasPrefix(entry, "MOXIA_GITHUB_PAT="),
			strings.HasPrefix(entry, "OCTOPUS_GITHUB_PAT="),
			strings.HasPrefix(entry, patInitHelperEnv+"="):
			continue
		}
		env = append(env, entry)
	}
	env = append(env, patInitHelperEnv+"=1")
	if moxia != nil {
		env = append(env, "MOXIA_GITHUB_PAT="+*moxia)
	}
	if legacyPAT != nil {
		env = append(env, "OCTOPUS_GITHUB_PAT="+*legacyPAT)
	}
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("child process failed: %v (output %q)", err, string(out))
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "PAT=") {
			return strings.Trim(strings.TrimPrefix(line, "PAT="), "\"")
		}
	}
	t.Fatalf("child output has no PAT line: %q", string(out))
	return ""
}

func TestGitHubPATInitEnvPrimaryOnlyAndExplicitEmpty(t *testing.T) {
	strPtr := func(value string) *string { return &value }

	cases := []struct {
		name      string
		moxia     *string
		legacyPAT *string
		want      string
	}{
		{name: "neither set", want: ""},
		{name: "primary wins", moxia: strPtr("moxia-token"), legacyPAT: strPtr("legacy-token"), want: "moxia-token"},
		{name: "legacy name is ignored", legacyPAT: strPtr("legacy-token"), want: ""},
		{name: "explicit empty primary stays empty", moxia: strPtr(""), legacyPAT: strPtr("legacy-token"), want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runPatInitChild(t, tc.moxia, tc.legacyPAT); got != tc.want {
				t.Fatalf("github_pat at package init: got %q want %q", got, tc.want)
			}
		})
	}
}
