package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// 限速计桶读的档必须与 relay 实际选路的档来自同一个解析器：这里钉住 middleware 侧
// 对四个头（含 Moxia 新名）的优先级与空白语义，冲突时必须与 relay/handlers 同解。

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
		{"all four conflict", map[string]string{
			"X-Moxia-Plan": "moxia-plan", "X-Moxia-Group": "moxia-group",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "moxia-plan"},
		{"moxia plan blank falls through", map[string]string{
			"X-Moxia-Plan": " ", "X-Moxia-Group": "moxia-group", "X-Octopus-Plan": "legacy-plan",
		}, "moxia-group"},
		{"moxia group beats legacy plan", map[string]string{
			"X-Moxia-Group": "moxia-group", "X-Octopus-Plan": "legacy-plan",
		}, "moxia-group"},
		{"legacy pair keeps old order", map[string]string{
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "legacy-plan"},
		{"legacy group only", map[string]string{"X-Octopus-Group": "legacy-group"}, "legacy-group"},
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

func TestRequestLimitHeaderPlanTrimsWhitespace(t *testing.T) {
	got := requestLimitHeaderPlan(planHeaderContext(t, map[string]string{"X-Moxia-Plan": "  vip-tier\t "}))
	if got != "vip-tier" {
		t.Fatalf("whitespace must be trimmed exactly like the legacy reader, got %q", got)
	}
}
