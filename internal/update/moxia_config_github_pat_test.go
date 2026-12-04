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
//   - 旧名 OCTOPUS_GITHUB_PAT 仍兼容；
//   - MOXIA_GITHUB_PAT 显式设成空串时就是「没有 token」，旧名下的令牌不会被复活
//     （秘密类开关，这一条最要紧）；
//   - 都没设就是空串（匿名读公开接口）。

const patInitHelperEnv = "MOXIA_TEST_PAT_INIT_HELPER"

func TestGitHubPATInitHelper(t *testing.T) {
	if os.Getenv(patInitHelperEnv) != "1" {
		t.Skip("helper process only")
	}
	fmt.Printf("PAT=%q\n", github_pat)
}

func runPatInitChild(t *testing.T, moxia, octopus *string) string {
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
	if octopus != nil {
		env = append(env, "OCTOPUS_GITHUB_PAT="+*octopus)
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

func TestGitHubPATInitEnvPrimaryLegacyAndExplicitEmpty(t *testing.T) {
	strPtr := func(value string) *string { return &value }

	cases := []struct {
		name    string
		moxia   *string
		octopus *string
		want    string
	}{
		{name: "neither set", want: ""},
		{name: "primary wins", moxia: strPtr("moxia-token"), octopus: strPtr("legacy-token"), want: "moxia-token"},
		{name: "legacy still honoured", octopus: strPtr("legacy-token"), want: "legacy-token"},
		{name: "explicit empty primary never revives the legacy token", moxia: strPtr(""), octopus: strPtr("legacy-token"), want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runPatInitChild(t, tc.moxia, tc.octopus); got != tc.want {
				t.Fatalf("github_pat at package init: got %q want %q", got, tc.want)
			}
		})
	}
}
