package httperror_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/httperror"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

// Literal bodies from the original server/resp contract. In particular, its
// OpenAI envelope used Gin maps (sorted keys), while native errors used a
// struct (declaration order). Do not derive these fixtures from either writer.
func TestFrozenErrorResponses(t *testing.T) {
	type writers struct {
		name   string
		plain  func(*gin.Context, int, string)
		coded  func(*gin.Context, int, string, string)
		openAI func(*gin.Context, int, string, string, string)
	}
	entries := []writers{
		{"neutral", httperror.Error, httperror.ErrorWithCode, httperror.OpenAIError},
		{"server", resp.Error, resp.ErrorWithCode, resp.OpenAIError},
	}
	cases := []struct {
		name, kind    string
		status        int
		typ, code     string
		message, body string
	}{
		{"bad-request", "plain", 400, "", "", "", `{"code":400,"message":""}`},
		{"unauthorized", "plain", 401, "", "", "请先登录", `{"code":401,"message":"请先登录"}`},
		{"payload-too-large", "coded", 413, "", "too_large", "图片太大", `{"code":413,"error_code":"too_large","message":"图片太大"}`},
		{"upgrade-required", "coded", 426, "", "", "升级", `{"code":426,"message":"升级"}`},
		{"rate-limited", "openai", 429, "rate_limit_error", "rate_limit", "稍后重试", `{"error":{"code":"rate_limit","message":"稍后重试","type":"rate_limit_error"}}`},
		{"internal", "openai", 500, "", "", "未知", `{"error":{"code":"","message":"未知","type":"invalid_request_error"}}`},
		{"bad-gateway", "coded", 502, "", "a&b", "上游 <响应>\n\"x\"\\", `{"code":502,"error_code":"a\u0026b","message":"上游 \u003c响应\u003e\n\"x\"\\"}`},
		{"unavailable", "openai", 503, "", "offline", "未就绪\t<&>", `{"error":{"code":"offline","message":"未就绪\t\u003c\u0026\u003e","type":"invalid_request_error"}}`},
	}
	for _, entry := range entries {
		for _, tc := range cases {
			t.Run(entry.name+"/"+tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				r := gin.New()
				var aborted, continued bool
				r.GET("/", func(c *gin.Context) {
					switch tc.kind {
					case "plain":
						entry.plain(c, tc.status, tc.message)
					case "coded":
						entry.coded(c, tc.status, tc.code, tc.message)
					case "openai":
						entry.openAI(c, tc.status, tc.typ, tc.code, tc.message)
					default:
						t.Fatalf("unknown fixture kind %q", tc.kind)
					}
					aborted = c.IsAborted()
				}, func(*gin.Context) { continued = true })
				r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
				if rec.Code != tc.status || rec.Body.String() != tc.body {
					t.Errorf("got %d %q, want %d %q", rec.Code, rec.Body.String(), tc.status, tc.body)
				}
				if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
					t.Errorf("unexpected content type %q", ct)
				}
				if !aborted || continued {
					t.Errorf("aborted = %t, next handler ran = %t", aborted, continued)
				}
			})
		}
	}
}
