package relay

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestMessagesOpeningUsageOnDeliveredFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, delta string
		want        int
	}{
		{"text", "", -1},
		{"reasoning", "", -1},
		{"sparse", `{"input_tokens":100}`, -1},
		{"reported-one", `{"output_tokens":1}`, 1},
		{"reported-many", `{"output_tokens":17}`, 17},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayChannelGateDB(t)
			key, user := seedRelayTestPrincipal(t)
			model := fmt.Sprintf("messages-opening-%s-%d", tc.name, time.Now().UnixNano())
			price.SetLLMPrice(model, dbmodel.LLMPrice{Input: 10, Output: 20})
			t.Cleanup(func() { price.SetLLMPrice(model, dbmodel.LLMPrice{}) })
			var hits atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":%q,\"role\":\"assistant\",\"type\":\"message\",\"usage\":{\"input_tokens\":100,\"output_tokens\":1}}}\n\n", model)
				kind := "text"
				if tc.name == "reasoning" {
					kind = "thinking"
				}
				fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":%q,%q:\"\"}}\n\n", kind, kind)
				fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":%q,%q:%q}}\n\n", kind+"_delta", kind, strings.Repeat("delivered sample ", 80))
				if tc.delta != "" {
					fmt.Fprintf(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":%s}\n\n", tc.delta)
				}
				// EOF before message_stop: HTTP 200 is committed, usage may still be provisional.
			}))
			defer up.Close()
			ch := createPathTestChannel(t, ctx, model, outbound.OutboundTypeAnthropic, up.URL, model, nil)
			body := `{"model":"` + model + `","stream":true,"max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`
			rec := wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages", body, nil, key.ID, user.ID)
			if hits.Load() != 1 || !strings.Contains(rec.Body.String(), "delivered sample") || !strings.Contains(rec.Body.String(), "event: error") {
				t.Fatalf("not a single delivered failure: hits=%d status=%d body=%q", hits.Load(), rec.Code, rec.Body.String())
			}
			rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, &dbmodel.RelayLogScope{APIKeyID: key.ID, Model: model})
			if err != nil || len(rows) != 1 {
				t.Fatalf("logs=%d err=%v", len(rows), err)
			}
			row := rows[0]
			if row.InputTokens != 100 {
				t.Errorf("lost input count: %d", row.InputTokens)
			}
			if tc.want < 0 {
				if row.OutputTokens <= 1 || row.UsageSource != dbmodel.RelayLogUsageSourceLocalEstimate {
					t.Errorf("opening count misclassified: output=%d source=%s", row.OutputTokens, row.UsageSource)
				}
			} else if row.OutputTokens != tc.want || row.UsageSource != dbmodel.RelayLogUsageSourceUpstream {
				t.Errorf("overrode authoritative count: output=%d source=%s", row.OutputTokens, row.UsageSource)
			}
			after, err := op.UserGet(user.ID)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := op.ChannelGet(ch.ID, ctx)
			if err != nil || len(stored.Keys) != 1 {
				t.Fatalf("reload channel: %v", err)
			}
			want := 100*10e-6 + float64(row.OutputTokens)*20e-6
			if math.Abs(100-after.Balance-want) > 1e-9 || math.Abs(stored.Keys[0].TotalCost-want) > 1e-9 {
				t.Errorf("settle once: user=%g key=%g want=%g", 100-after.Balance, stored.Keys[0].TotalCost, want)
			}
		})
	}
}
