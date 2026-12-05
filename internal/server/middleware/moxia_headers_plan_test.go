package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// 限速计桶读的档必须与 relay 实际选路的档来自同一个解析器：这里钉住 middleware 侧
// 只认 Moxia 新名（X-Moxia-Plan > X-Moxia-Group），并钉住「旧名 X-Octopus-Plan /
// X-Octopus-Group 一律不选路」——旧名进选路 = 计桶按旧档、请求按空档，两边都不是
// 调用方看到的那条上限。

func planHeaderContext(t *testing.T, header map[string]string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	for key, value := range header {
		c.Request.Header.Set(key, value)
	}
	return c
}

func TestRequestLimitHeaderPlanPriority(t *testing.T) {
	cases := []struct {
		name   string
		header map[string]string
		want   string
	}{
		{"moxia plan wins", map[string]string{
			"X-Moxia-Plan": "moxia-plan", "X-Moxia-Group": "moxia-group",
		}, "moxia-plan"},
		{"moxia plan blank falls through to moxia group", map[string]string{
			"X-Moxia-Plan": " ", "X-Moxia-Group": "moxia-group",
		}, "moxia-group"},
		{"moxia group only", map[string]string{"X-Moxia-Group": "moxia-group"}, "moxia-group"},
		{"none", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestLimitHeaderPlan(planHeaderContext(t, tc.header)); got != tc.want {
				t.Fatalf("requestLimitHeaderPlan: got %q want %q", got, tc.want)
			}
		})
	}
}

// 旧名不参与计桶：只带旧名 = 无方案桶；旧名与新名冲突 = 新名赢；新名全空也不回落旧名。
func TestRequestLimitHeaderPlanIgnoresLegacyNames(t *testing.T) {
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
		{"legacy loses to moxia plan", map[string]string{
			"X-Moxia-Plan": "moxia-plan",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "moxia-plan"},
		{"blank moxia never falls back to legacy", map[string]string{
			"X-Moxia-Plan": " ", "X-Moxia-Group": "  ",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestLimitHeaderPlan(planHeaderContext(t, tc.header)); got != tc.want {
				t.Fatalf("legacy plan headers must never select a bucket: got %q want %q", got, tc.want)
			}
		})
	}
}

func TestRequestLimitHeaderPlanTrimsWhitespace(t *testing.T) {
	got := requestLimitHeaderPlan(planHeaderContext(t, map[string]string{"X-Moxia-Plan": "  vip-tier\t "}))
	if got != "vip-tier" {
		t.Fatalf("whitespace must be trimmed exactly like the legacy reader, got %q", got)
	}
}
