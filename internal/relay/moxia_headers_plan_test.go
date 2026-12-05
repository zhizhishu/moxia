package relay

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/requestctx"
)

// 方案头（档位点名）的两代名字，Route B 纯血 Moxia 口径：
//
//   - **只有 Moxia 新名能选路**：X-Moxia-Plan > X-Moxia-Group（requestctx.PlanHeaderNames）；
//   - 退役的 X-Octopus-Plan / X-Octopus-Group **一个都不选路**：旧名即使被客户端发上来，
//     也解析不出任何档，请求按「没点名」处理（本文件里出现的旧名字面量是**故意的**
//     legacy 安全用例，不是还在用的配置名）；
//   - 但四个头**一个都不许出站**：名单只有一份（requestctx.StrippedPlanHeaderNames），
//     hopByHopHeaders 从它灌入。少剥任何一个，下游选的档就会出现在上游请求里，既是
//     行为泄漏也是 shape 偏差。

func TestPlanHeaderFamilyIsStrippedUpstream(t *testing.T) {
	if len(requestctx.StrippedPlanHeaderNames) != 4 {
		t.Fatalf("strip list must keep all four plan headers (2 moxia + 2 retired), got %v", requestctx.StrippedPlanHeaderNames)
	}
	for _, name := range requestctx.StrippedPlanHeaderNames {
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
		{"moxia plan wins", map[string]string{"X-Moxia-Plan": "moxia-plan"}, "moxia-plan"},
		{"moxia group fills in", map[string]string{"X-Moxia-Group": "moxia-group"}, "moxia-group"},
		{"moxia plan beats moxia group", map[string]string{
			"X-Moxia-Plan": "moxia-plan", "X-Moxia-Group": "moxia-group",
		}, "moxia-plan"},
		{"all four conflict", map[string]string{
			"X-Moxia-Plan": "moxia-plan", "X-Moxia-Group": "moxia-group",
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, "moxia-plan"},
		{"moxia group beats legacy plan", map[string]string{
			"X-Moxia-Group": "moxia-group", "X-Octopus-Plan": "legacy-plan",
		}, "moxia-group"},
		// 退役旧名不选路：只发旧名 = 没点名。
		{"legacy pair chooses nothing", map[string]string{
			"X-Octopus-Plan": "legacy-plan", "X-Octopus-Group": "legacy-group",
		}, ""},
		{"legacy group chooses nothing", map[string]string{"X-Octopus-Group": "legacy-group"}, ""},
		{"blank moxia plan falls through to moxia group", map[string]string{
			"X-Moxia-Plan": "   ", "X-Moxia-Group": "moxia-group", "X-Octopus-Plan": "legacy-plan",
		}, "moxia-group"},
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

// TestLegacyPlanHeadersNeverChooseRouting 把「旧名不选路」单独钉死：旧名字面量只在这类
// legacy 安全兼容用例里出现。客户端只发旧名时，解析结果必须是空——不是旧值、也不是站点
// 默认档顶替（默认档由 op.AccessPlanSelectStrict 处理，与「点了名」是两回事）。
func TestLegacyPlanHeadersNeverChooseRouting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("X-Octopus-Plan", "vip")
	c.Request.Header.Set("X-Octopus-Group", "svip")

	if got := accessPlanHeader(c); got != "" {
		t.Fatalf("a retired plan header must not choose a plan, got %q", got)
	}
	if got := requestctx.PlanHeader(c); got != "" {
		t.Fatalf("shared resolver must ignore retired plan headers, got %q", got)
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

	for _, name := range requestctx.StrippedPlanHeaderNames {
		if got := upstreamReq.Header.Get(name); got != "" {
			t.Fatalf("plan header %q leaked upstream: %q", name, got)
		}
	}
	// 退役旧名同样必须一个字节都不出站（它们只用于本地剥离，不参与任何上游语义）。
	for _, name := range requestctx.LegacyPlanHeaderNames {
		if got := upstreamReq.Header.Get(name); got != "" {
			t.Fatalf("retired plan header %q leaked upstream: %q", name, got)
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
