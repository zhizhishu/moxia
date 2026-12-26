package relay

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
)

func TestV2UsageScannerIgnoresEscapedAndNestedUsageAcrossChunks(t *testing.T) {
	body := `{"id":"x","note":"fake \"usage\":{\"prompt_tokens\":999,\"completion_tokens\":999,\"total_tokens\":1998}","meta":{"usage":{"prompt_tokens":500,"completion_tokens":500,"total_tokens":1000}},"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
	for split := 1; split < len(body); split++ {
		s := newUsageScannerT2()
		s.Feed([]byte(body[:split]))
		s.Feed([]byte(body[split:]))
		u := s.Usage()
		if u == nil || u.InputTokenCount() != 7 || u.OutputTokenCount() != 3 || u.TotalTokens != 10 {
			t.Fatalf("split %d: got %+v, want top-level usage 7/3/10", split, u)
		}
	}
	// Only escaped/nested usage: nothing authoritative may be extracted.
	onlyFake := `{"note":"{\"usage\":{\"prompt_tokens\":99,\"completion_tokens\":9}}","meta":{"usage":{"prompt_tokens":50,"completion_tokens":5}}}`
	s := newUsageScannerT2()
	s.Feed([]byte(onlyFake))
	if u := s.Usage(); u != nil {
		t.Fatalf("escaped/nested usage must be ignored, got %+v", u)
	}
}

func TestV2UsageScannerLatestSmallerAuthoritativeUsageReplacesEstimate(t *testing.T) {
	s := newUsageScannerT2()
	s.Feed([]byte(`{"id":"a","choices":[{"index":0,"delta":{"content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`))
	s.Feed([]byte(`{"id":"a","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	u := s.Usage()
	if u == nil || u.InputTokenCount() != 10 || u.OutputTokenCount() != 2 || u.TotalTokens != 12 {
		t.Fatalf("latest smaller usage did not replace estimate: %+v", u)
	}

	// Responses terminal envelope: response.usage is authoritative.
	r := newUsageScannerT2()
	payload := `{"type":"response.completed","response":{"id":"resp_v2","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`
	r.Feed([]byte(payload[:17]))
	r.Feed([]byte(payload[17:]))
	ru := r.Usage()
	if ru == nil || ru.InputTokenCount() != 5 || ru.OutputTokenCount() != 2 || ru.TotalTokens != 7 {
		t.Fatalf("response.usage not extracted: %+v", ru)
	}
}

func TestV2NonStreamAndTaskSettleUseTopLevelUsageNotNested(t *testing.T) {
	body := `{"data":[],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6},"meta":{"usage":{"prompt_tokens":400,"completion_tokens":200,"total_tokens":600}}}`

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
	if usage == nil || usage.InputTokenCount() != 4 || usage.OutputTokenCount() != 2 || usage.TotalTokens != 6 {
		t.Fatalf("non-stream usage=%+v, want top-level 4/2/6", usage)
	}

	task := dbmodel.ImageTask{
		Cost:            0,
		BillingMode:     imageBillingModeToken,
		ImageCount:      1,
		BillingSnapshot: imageTaskSettleSnapshot(t, 10, 20),
	}
	settlement := ImageTaskSettle(task, []byte(body))
	if settlement.usage == nil || settlement.usage.InputTokenCount() != 4 || settlement.usage.OutputTokenCount() != 2 {
		t.Fatalf("task settle usage=%+v, want top-level 4/2", settlement.usage)
	}
	if want := 4*10e-6 + 2*20e-6; math.Abs(settlement.Cost-want) > 1e-12 {
		t.Fatalf("task settle cost=%v want %v", settlement.Cost, want)
	}
}

func TestV2RawStreamEmptyChoicesOpenerThenErrorWithUsageDoesNotBill(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-v2-empty-opener-unbilled"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"cmpl_v2_open","object":"chat.completion.chunk","created":1,"model":"`+modelName+`","choices":[]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"error":{"message":"upstream exploded after opener"},"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}}`+"\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "v2-empty-opener-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	keyID := reloaded.Keys[0].ID

	rec, c := wave3R2T2RawRequest(t, "/v1/completions",
		`{"model":"`+modelName+`","prompt":"hello","stream":true}`, key.ID, user.ID)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	after := op.StatsTotalGet()

	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits=%d want 1", got)
	}
	if body := rec.Body.String(); !strings.Contains(body, "upstream_error") || !strings.HasPrefix(body, "data: ") {
		t.Fatalf("expected one safe error frame, got %q", body)
	}
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 100 - afterUser.Balance; math.Abs(charged) > 1e-12 {
		t.Fatalf("empty choices opener + error with usage charged user %v, want 0", charged)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; got.ID != keyID || math.Abs(got.TotalCost) > 1e-12 {
		t.Fatalf("empty choices opener + error charged channel key %v, want 0 (key=%+v)", got.TotalCost, got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Fatalf("stats success +%d failure +%d, want +0/+1", success, failed)
	}
}
