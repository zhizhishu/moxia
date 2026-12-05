package requestctx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// Route B（纯血 Moxia）的方案头契约：
//
//	选路：    X-Moxia-Plan > X-Moxia-Group        （PlanHeaderNames，只此两名）
//	绝不选路：X-Octopus-Plan / X-Octopus-Group     （LegacyPlanHeaderNames）
//	剥离+脱敏：上面四名                              （StrippedPlanHeaderNames）
//
// 前两组是「解析器能看谁」，第三组是「谁必须被彻底剥掉/遮蔽」，三者不许混用：
// 旧名进选路名单 = 退回路由双口径；旧名掉出剥离名单 = 本地方案选择泄漏给上游。

func headerLookup(header http.Header) func(string) string {
	return func(name string) string { return header.Get(name) }
}

func TestPlanHeaderPriorityWithinMoxiaFamily(t *testing.T) {
	cases := []struct {
		name   string
		header map[string]string
		want   string
	}{
		{"both moxia names set", map[string]string{
			"X-Moxia-Plan": "moxia-plan", "X-Moxia-Group": "moxia-group",
		}, "moxia-plan"},
		{"moxia plan blank falls through", map[string]string{
			"X-Moxia-Plan": "  ", "X-Moxia-Group": "moxia-group",
		}, "moxia-group"},
		{"moxia group only", map[string]string{"X-Moxia-Group": "moxia-group"}, "moxia-group"},
		{"moxia plan only", map[string]string{"X-Moxia-Plan": "moxia-plan"}, "moxia-plan"},
		{"nothing set", nil, ""},
		{"only blank values", map[string]string{
			"X-Moxia-Plan": " ", "X-Moxia-Group": "\t",
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{}
			for key, value := range tc.header {
				header.Set(key, value)
			}
			if got := PlanHeaderFrom(headerLookup(header)); got != tc.want {
				t.Fatalf("PlanHeaderFrom: got %q want %q", got, tc.want)
			}
		})
	}
}

// 旧名一律不被选中：旧名单独出现 = 没点名；旧名与新名冲突 = 新名赢；两个旧名同时出现
// 也不能拼出一个档来。这条是「旧方案头不再参与选路」的正面断言。
func TestLegacyPlanHeadersAreNeverSelected(t *testing.T) {
	cases := []struct {
		name   string
		header map[string]string
		want   string
	}{
		{"legacy plan only", map[string]string{"X-Octopus-Plan": "legacy-plan"}, ""},
		{"legacy group only", map[string]string{"X-Octopus-Group": "legacy-group"}, ""},
		{"both legacy names", map[string]string{
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, ""},
		{"legacy names lose to moxia plan", map[string]string{
			"X-Moxia-Plan": "moxia-plan",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "moxia-plan"},
		{"legacy names lose to moxia group", map[string]string{
			"X-Moxia-Group":  "moxia-group",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "moxia-group"},
		{"blank moxia names do not fall back to legacy", map[string]string{
			"X-Moxia-Plan": " ", "X-Moxia-Group": "\t",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{}
			for key, value := range tc.header {
				header.Set(key, value)
			}
			if got := PlanHeaderFrom(headerLookup(header)); got != tc.want {
				t.Fatalf("legacy plan headers must never be selected: got %q want %q", got, tc.want)
			}
		})
	}
}

func TestPlanHeaderTrimsWhitespaceLikeBefore(t *testing.T) {
	header := http.Header{"X-Moxia-Plan": {"  vip-tier\t"}}
	if got := PlanHeaderFrom(headerLookup(header)); got != "vip-tier" {
		t.Fatalf("whitespace must be trimmed exactly like the old implementation, got %q", got)
	}
}

func TestPlanHeaderFromGinContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = &http.Request{Header: http.Header{
		"X-Moxia-Plan":       {"winner"},
		"X-Octopus-Plan":     {"loser"},
		"X-Octopus-Group":    {"loser-group"},
		"X-Unrelated-Header": {"ignored"},
	}}
	if got := PlanHeader(c); got != "winner" {
		t.Fatalf("PlanHeader: got %q want winner", got)
	}
	if got := PlanHeader(nil); got != "" {
		t.Fatalf("nil context must resolve to empty, got %q", got)
	}
	if got := PlanHeaderFrom(nil); got != "" {
		t.Fatalf("nil lookup must resolve to empty, got %q", got)
	}

	// 只有旧名：解析结果必须是空串（旧头不选路）。
	legacyOnly, _ := gin.CreateTestContext(httptest.NewRecorder())
	legacyOnly.Request = &http.Request{Header: http.Header{
		"X-Octopus-Plan":  {"legacy-plan"},
		"X-Octopus-Group": {"legacy-group"},
	}}
	if got := PlanHeader(legacyOnly); got != "" {
		t.Fatalf("legacy-only context must resolve to empty, got %q", got)
	}
}

func assertLowercaseList(t *testing.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d names %v, want %d %v", label, len(got), got, len(want), want)
	}
	for i, name := range want {
		if got[i] != name {
			t.Fatalf("%s[%d]: got %q want %q", label, i, got[i], name)
		}
		// Lowercase on purpose: relay's outbound strip map and the telemetry mask set
		// are keyed by lowercase names.
		if got[i] != strings.ToLower(got[i]) {
			t.Fatalf("%s must stay lowercase: %q", label, got[i])
		}
	}
}

func TestPlanHeaderNamesAreMoxiaOnlyAndLowercase(t *testing.T) {
	assertLowercaseList(t, "PlanHeaderNames", PlanHeaderNames, []string{"x-moxia-plan", "x-moxia-group"})
}

func TestLegacyPlanHeaderNamesAreOctopusOnlyAndLowercase(t *testing.T) {
	assertLowercaseList(t, "LegacyPlanHeaderNames", LegacyPlanHeaderNames, []string{"x-octopus-plan", "x-octopus-group"})
}

// StrippedPlanHeaderNames 是剥离/脱敏的唯一口径：必须正好是新名 + 旧名四条，
// 且必须**包含**旧名（旧名掉出这份名单 = 出站泄漏 + 遥测泄漏）。
func TestStrippedPlanHeaderNamesCoversNewAndLegacy(t *testing.T) {
	assertLowercaseList(t, "StrippedPlanHeaderNames", StrippedPlanHeaderNames,
		[]string{"x-moxia-plan", "x-moxia-group", "x-octopus-plan", "x-octopus-group"})

	// 结构不变式：Stripped = PlanHeaderNames ++ LegacyPlanHeaderNames（顺序固定）。
	want := append(append([]string{}, PlanHeaderNames...), LegacyPlanHeaderNames...)
	assertLowercaseList(t, "Stripped == Plan ++ Legacy", StrippedPlanHeaderNames, want)

	// 旧名一个都不能出现在选路名单里。
	for _, legacy := range LegacyPlanHeaderNames {
		for _, selectable := range PlanHeaderNames {
			if legacy == selectable {
				t.Fatalf("legacy plan header %q must not be selectable", legacy)
			}
		}
		// 旧名仍然必须能被剥离/遮蔽。
		found := false
		for _, stripped := range StrippedPlanHeaderNames {
			if stripped == legacy {
				found = true
			}
		}
		if !found {
			t.Fatalf("legacy plan header %q must stay in StrippedPlanHeaderNames", legacy)
		}
	}
}
