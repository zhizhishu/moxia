package requestctx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// 方案头只有一个解析器，优先级是硬契约：
//
//	X-Moxia-Plan > X-Moxia-Group > X-Octopus-Plan > X-Octopus-Group
//
// 取第一个 trim 空白后非空的值。这几个用例同时钉住「全四个头互相冲突时是谁赢」，
// 因为选路、计桶、模型清单都靠它保持一致。

func headerLookup(header http.Header) func(string) string {
	return func(name string) string { return header.Get(name) }
}

func TestPlanHeaderPriorityAcrossBothFamilies(t *testing.T) {
	cases := []struct {
		name   string
		header map[string]string
		want   string
	}{
		{"all four set", map[string]string{
			"X-Moxia-Plan": "moxia-plan", "X-Moxia-Group": "moxia-group",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "moxia-plan"},
		{"moxia plan empty falls to moxia group", map[string]string{
			"X-Moxia-Plan": "  ", "X-Moxia-Group": "moxia-group", "X-Octopus-Plan": "legacy-plan",
		}, "moxia-group"},
		{"moxia family beats legacy plan", map[string]string{
			"X-Moxia-Group": "moxia-group", "X-Octopus-Plan": "legacy-plan",
		}, "moxia-group"},
		{"legacy plan before legacy group", map[string]string{
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "legacy-plan"},
		{"legacy group is the last resort", map[string]string{
			"X-Octopus-Group": "legacy-group",
		}, "legacy-group"},
		{"nothing set", nil, ""},
		{"only blank values", map[string]string{
			"X-Moxia-Plan": " ", "X-Moxia-Group": "\t", "X-Octopus-Plan": "", "X-Octopus-Group": "  ",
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

func TestPlanHeaderTrimsWhitespaceLikeBefore(t *testing.T) {
	header := http.Header{"X-Octopus-Plan": {"  vip-tier\t"}}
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
}

func TestPlanHeaderNamesOrderAndLowercase(t *testing.T) {
	want := []string{"x-moxia-plan", "x-moxia-group", "x-octopus-plan", "x-octopus-group"}
	if len(PlanHeaderNames) != len(want) {
		t.Fatalf("PlanHeaderNames: got %d names, want %d", len(PlanHeaderNames), len(want))
	}
	for i, name := range want {
		if PlanHeaderNames[i] != name {
			t.Fatalf("PlanHeaderNames[%d]: got %q want %q", i, PlanHeaderNames[i], name)
		}
		// Lowercase on purpose: relay's outbound strip map is keyed by lowercase
		// names, and header lookup is case-insensitive anyway.
		if PlanHeaderNames[i] != strings.ToLower(PlanHeaderNames[i]) {
			t.Fatalf("plan header names must stay lowercase for the strip map: %q", PlanHeaderNames[i])
		}
	}
}
