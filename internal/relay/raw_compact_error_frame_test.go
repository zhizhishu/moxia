package relay

import (
	"net/http"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
)

// compact + StopOnResponsesTerminal 同开时，三种错误帧形（Fusion 三轮高危 2 与 15:55 复现②）：
// 具名 event:error、顶层 type:error、无事件名多行 JSON——客户端都只能拿到一帧经
// clientSafeUpstreamMessage 打码的安全文案，上游原文（key/URL/原 message）一个字母都不泄。
func TestRawCompactUpstreamErrorFrameShapesAreRedacted(t *testing.T) {
	shapes := []struct {
		name  string
		frame func(key, url string) string
	}{
		{"named_event_error", func(key, url string) string {
			return "event: error\n" + `data: {"error":{"message":"denied ` + key + ` at ` + url + `","type":"invalid_request_error"}}` + "\n\n"
		}},
		{"top_level_type_error", func(key, url string) string {
			return `data: {"type":"error","message":"denied ` + key + ` at ` + url + `"}` + "\n\n"
		}},
		{"multiline_no_event", func(key, url string) string {
			return "data: {\"error\":\n" + `data: {"message":"denied ` + key + ` at ` + url + `","type":"invalid_request_error"}}` + "\n\n"
		}},
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			ctx := setupRelayErrorDB(t)
			setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")
			const upstreamKey = "sk-compact-shape-secret"
			var upstreamURL string
			upstream, _ := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(shape.frame(upstreamKey, upstreamURL)))
			})
			upstreamURL = upstream.URL
			createRawProtocolGroup(t, ctx, upstream.URL, "compact-shape-model", "compact-shape-model", upstreamKey)

			rec, c := newPathTestGin(http.MethodPost, "/v1/responses/compact",
				`{"model":"compact-shape-model","input":"x","stream":true}`)
			RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)

			body := rec.Body.String()
			if strings.Contains(body, upstreamKey) || strings.Contains(body, upstreamURL) {
				t.Fatalf("client stream leaks upstream secret/URL: %q", body)
			}
			// clientSafeUpstreamMessage 的合规输出允许保留脱敏后的 message 文本
			// （"denied [已省略] at [已省略]"），不允许的是原文里未经打码的 key/URL。
			if strings.Contains(body, upstreamURL+"/v1") || strings.Contains(body, upstreamKey[:12]) {
				t.Fatalf("client stream leaks unredacted secret material: %q", body)
			}
			if got := strings.Count(body, "data:"); got == 0 {
				t.Fatalf("client must receive a safe error frame, got %q", body)
			}
		})
	}
}
