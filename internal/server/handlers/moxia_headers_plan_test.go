package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// 模型清单/范围读的档必须与 relay 选路、middleware 计桶同源（requestctx.PlanHeader）：
// 只有 Moxia 新名（X-Moxia-Plan > X-Moxia-Group）能选档；旧名 X-Octopus-Plan /
// X-Octopus-Group 一律解析不出档（清单不能按一个「没人点过」的旧档收窄或放行）。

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
		{"moxia plan wins", map[string]string{
			"X-Moxia-Plan": "moxia-plan", "X-Moxia-Group": "moxia-group",
		}, "moxia-plan"},
		{"moxia plan blank falls through to moxia group", map[string]string{
			"X-Moxia-Plan": " ", "X-Moxia-Group": "moxia-group",
		}, "moxia-group"},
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

// 旧名不选档：只带旧名 = 没点名；旧名与新名冲突 = 新名赢。
func TestModelListAccessPlanHeaderIgnoresLegacyNames(t *testing.T) {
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelListAccessPlanHeader(listingHeaderContext(t, tc.header)); got != tc.want {
				t.Fatalf("legacy plan headers must never narrow the model list: got %q want %q", got, tc.want)
			}
		})
	}
}
