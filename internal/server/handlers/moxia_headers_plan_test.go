package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// 模型清单/范围读的档必须与 relay 选路、middleware 计桶同源（requestctx.PlanHeader）：
// 这四个头互相冲突时，三处必须都取 X-Moxia-Plan 那一档，否则清单会按 A 档收窄、
// 请求却按 B 档放行。

func listingHeaderContext(t *testing.T, header map[string]string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	for key, value := range header {
		c.Request.Header.Set(key, value)
	}
	return c
}

func TestModelListAccessPlanHeaderPriority(t *testing.T) {
	cases := []struct {
		name   string
		header map[string]string
		want   string
	}{
		{"all four conflict", map[string]string{
			"X-Moxia-Plan": "moxia-plan", "X-Moxia-Group": "moxia-group",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "moxia-plan"},
		{"moxia group beats legacy plan", map[string]string{
			"X-Moxia-Group": "moxia-group", "X-Octopus-Plan": "legacy-plan",
		}, "moxia-group"},
		{"legacy pair keeps old order", map[string]string{
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "legacy-plan"},
		{"none", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelListAccessPlanHeader(listingHeaderContext(t, tc.header)); got != tc.want {
				t.Fatalf("modelListAccessPlanHeader: got %q want %q", got, tc.want)
			}
		})
	}
}
