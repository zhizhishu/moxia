package relay

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// maxSSEEventSize 是**包级 init** 读环境变量得到的（relay/type.go）。包级初始化只跑
// 一次，测试进程内改环境变量看不到差别，所以这里用「重新起一个自己」的子进程去观察：
//
//   - MOXIA_RELAY_MAX_SSE_EVENT_SIZE 生效（唯一口径：旧名已退役，不再回落）；
//   - 显式设成空串时回到默认值；
//   - 非法/非正值回到默认值。

const sseInitHelperEnv = "MOXIA_TEST_SSE_INIT_HELPER"

const defaultMaxSSEEventSizeForTest = 32 * 1024 * 1024

func TestMaxSSEEventSizeInitHelper(t *testing.T) {
	if os.Getenv(sseInitHelperEnv) != "1" {
		t.Skip("helper process only")
	}
	fmt.Printf("MAX_SSE=%d\n", maxSSEEventSize)
}

func runSSEInitChild(t *testing.T, moxia *string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMaxSSEEventSizeInitHelper$")
	env := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		switch {
		case strings.HasPrefix(entry, "MOXIA_RELAY_MAX_SSE_EVENT_SIZE="),
			strings.HasPrefix(entry, sseInitHelperEnv+"="):
			continue
		}
		env = append(env, entry)
	}
	env = append(env, sseInitHelperEnv+"=1")
	if moxia != nil {
		env = append(env, "MOXIA_RELAY_MAX_SSE_EVENT_SIZE="+*moxia)
	}
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("child process failed: %v (output %q)", err, string(out))
	}
	var got int
	if _, scanErr := fmt.Sscanf(extractMaxSSELine(string(out)), "MAX_SSE=%d", &got); scanErr != nil {
		t.Fatalf("parse child output %q: %v", string(out), scanErr)
	}
	return got
}

func extractMaxSSELine(output string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "MAX_SSE=") {
			return strings.TrimSpace(line)
		}
	}
	return output
}

func TestMaxSSEEventSizeInitEnvPrimaryAndExplicitEmpty(t *testing.T) {
	strPtr := func(value string) *string { return &value }

	cases := []struct {
		name  string
		moxia *string
		want  int
	}{
		{name: "not set", want: defaultMaxSSEEventSizeForTest},
		{name: "moxia name wins", moxia: strPtr("4096"), want: 4096},
		{name: "explicit empty keeps the default", moxia: strPtr(""), want: defaultMaxSSEEventSizeForTest},
		{name: "invalid keeps the default", moxia: strPtr("not-a-number"), want: defaultMaxSSEEventSizeForTest},
		{name: "non-positive keeps the default", moxia: strPtr("0"), want: defaultMaxSSEEventSizeForTest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runSSEInitChild(t, tc.moxia); got != tc.want {
				t.Fatalf("maxSSEEventSize at package init: got %d want %d", got, tc.want)
			}
		})
	}
}
