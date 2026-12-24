package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestProxySSENonSSEBodyRedactsSecretsPinnedMode pins that the non-SSE
// content-type error path passes the upstream body through upstreamBodySummary:
// 上游回显的凭据形状（JWT / sk- / 长 hex）在进管理员日志与错误文本前就被遮蔽（B01），
// 不再原样回显。
func TestProxySSENonSSEBodyRedactsSecretsPinnedMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	body := `{"error":{"message":"bad key sk-test1234567890abcdefgh token ` + jwt + ` hex 0123456789abcdef0123456789abcdef"}}`

	respUp := &http.Response{
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
		StatusCode: 401,
	}
	respUp.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/images", nil)

	_, _, _, err := proxySSEWithOptions(context.Background(), c, respUp, 30, nil, proxySSEOptions{ScanAllData: true})
	if err == nil {
		t.Fatal("expected error for non-SSE content-type")
	}
	msg := err.Error()
	for _, secret := range []string{jwt, "sk-test1234567890abcdefgh", "0123456789abcdef0123456789abcdef"} {
		if strings.Contains(msg, secret) {
			t.Fatalf("B01: upstream credential must be masked (leaked %q): %s", secret[:12]+"...", msg)
		}
	}
	if !strings.Contains(msg, "[redacted]") {
		t.Fatalf("B01: a redaction marker must appear, got: %s", msg)
	}
	// 非凭据文本仍然保留，不能被整段丢掉。
	if !strings.Contains(msg, "bad key") {
		t.Fatalf("B01: plain upstream text must survive masking, got: %s", msg)
	}
}
