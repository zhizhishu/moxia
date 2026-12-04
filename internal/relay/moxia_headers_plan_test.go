package relay

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/requestctx"
)

// 方案头（档位点名）四名——X-Moxia-Plan / X-Moxia-Group / X-Octopus-Plan /
// X-Octopus-Group——只用于本地选路、限速计桶、模型清单：
//
//   - 选路口径与 middleware/handlers 同源（requestctx.PlanHeader），四头冲突时取
//     X-Moxia-Plan；
//   - 四个头一个都不许出站；少剥任何一个，下游选的档就会出现在上游请求里，
//     既是行为泄漏也是 shape 偏差。

func TestPlanHeaderFamilyIsStrippedUpstream(t *testing.T) {
	for _, name := range requestctx.PlanHeaderNames {
		if !hopByHopHeaders[name] {
			t.Fatalf("plan header %q must be registered in hopByHopHeaders", name)
		}
		if shouldForwardClientHeader(name) {
			t.Fatalf("plan header %q must never be forwarded upstream", name)
		}
		// 大小写不同的同一名字也必须被剥掉（查表用小写）。
		if shouldForwardClientHeader(http.CanonicalHeaderKey(name)) {
			t.Fatalf("plan header %q (canonical form) must never be forwarded upstream", name)
		}
	}
}

func TestRelayAccessPlanHeaderPriority(t *testing.T) {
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
		{"legacy pair keeps the old plan-first order", map[string]string{
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "legacy-plan"},
		{"legacy group only", map[string]string{"X-Octopus-Group": "legacy-group"}, "legacy-group"},
		{"none", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			for key, value := range tc.header {
				c.Request.Header.Set(key, value)
			}
			if got := accessPlanHeader(c); got != tc.want {
				t.Fatalf("accessPlanHeader: got %q want %q", got, tc.want)
			}
			// relay 与 middleware/handlers 必须同解：同一个上下文交给共享解析器。
			if got := requestctx.PlanHeader(c); got != tc.want {
				t.Fatalf("shared resolver disagrees with relay: got %q want %q", got, tc.want)
			}
		})
	}
}

// TestPlanHeadersNeverReachUpstream 走真实 copyHeaders 路径：四个头同时带、值互相
// 冲突，出站请求里一个都不能留下（客户端自己发的与渠道 CustomHeader 都不该被它们
// 顶替；这里只钉「不泄漏」）。
func TestPlanHeadersNeverReachUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("X-Moxia-Plan", "moxia-plan")
	c.Request.Header.Set("X-Moxia-Group", "moxia-group")
	c.Request.Header.Set("X-Octopus-Plan", "legacy-plan")
	c.Request.Header.Set("X-Octopus-Group", "legacy-group")
	c.Request.Header.Set("Authorization", "Bearer client")
	c.Request.Header.Set("Accept", "application/json")

	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/messages", nil)
	ra := &relayAttempt{
		relayRequest: &relayRequest{c: c},
		channel:      &dbmodel.Channel{},
	}

	ra.copyHeaders(upstreamReq)

	for _, name := range requestctx.PlanHeaderNames {
		if got := upstreamReq.Header.Get(name); got != "" {
			t.Fatalf("plan header %q leaked upstream: %q", name, got)
		}
	}
	// 非方案头照旧转（证明剥的是这四个，而不是整批丢掉）。
	if got := upstreamReq.Header.Get("Accept"); got != "application/json" {
		t.Fatalf("unrelated client header must still be forwarded, got %q", got)
	}
	if got := upstreamReq.Header.Get("Authorization"); got != "" {
		t.Fatalf("client authorization must stay filtered, got %q", got)
	}
}
