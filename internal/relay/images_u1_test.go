package relay

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

func TestU1ProxyNonStreamSettlesLatestCumulativeUsage(t *testing.T) {
	const body = `{"data":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2},"meta":{"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}}`
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
	up := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	usage, written, _, err := proxyNonStreamWithResponseID(c, up)
	if err != nil || !written {
		t.Fatalf("proxy non-stream: written=%v err=%v", written, err)
	}
	if w.Body.String() != body {
		t.Fatalf("downstream body changed: %q", w.Body.String())
	}
	if usage == nil || usage.InputTokenCount() != 10 || usage.OutputTokenCount() != 5 || usage.TotalTokens != 15 {
		t.Fatalf("usage did not settle latest cumulative snapshot: %+v", usage)
	}
}

func TestU1ImageTaskSettleTokenModeSettlesLatestCumulativeUsage(t *testing.T) {
	task := dbmodel.ImageTask{
		Cost:            0,
		BillingMode:     imageBillingModeToken,
		ImageCount:      1,
		BillingSnapshot: imageTaskSettleSnapshot(t, 10, 20),
	}
	body := `{"data":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2},"meta":{"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}}`
	settlement := ImageTaskSettle(task, []byte(body))
	if settlement.usage == nil || settlement.usage.InputTokenCount() != 10 || settlement.usage.OutputTokenCount() != 5 {
		t.Fatalf("usage did not settle latest cumulative snapshot: %+v", settlement.usage)
	}
	wantCost := 10*10e-6 + 5*20e-6
	if math.Abs(settlement.Cost-wantCost) > 1e-12 {
		t.Fatalf("token settlement cost=%v want %v", settlement.Cost, wantCost)
	}
}
