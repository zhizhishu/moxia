package model_audit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"gorm.io/gorm"
)

func TestOrdinaryCancellationPersistsPaidEvidence(t *testing.T) {
	for _, mode := range []string{"response_returned", "send_canceled", "schedule", "echo_mismatch", "passive_hint", "normal_retry", "retry_cancel_at_write"} {
		t.Run(mode, func(t *testing.T) {
			baseCtx := auditTestDB(t)
			ctx, cancel := context.WithCancel(baseCtx)
			defer cancel()
			var calls atomic.Int32
			serverStop := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch mode {
				case "send_canceled":
					cancel() // The upstream has received this paid request; never auto-buy another.
					select {
					case <-r.Context().Done():
					case <-serverStop:
					}
				case "schedule", "echo_mismatch", "passive_hint", "normal_retry", "retry_cancel_at_write":
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"audit","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`))
				}
			}))
			t.Cleanup(func() {
				close(serverStop)
				upstream.CloseClientConnections()
				upstream.Close()
			})
			channel := model.Channel{
				Name: mode, Enabled: true, Type: outbound.OutboundTypeOpenAIChat, Model: "gpt-4o",
				BaseUrls: []model.BaseUrl{{URL: upstream.URL}}, Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "k"}},
			}
			if err := op.ChannelCreate(&channel, baseCtx); err != nil {
				t.Fatal(err)
			}
			logRow := model.RelayLog{ID: 424243, ChannelId: channel.ID}
			if err := db.GetDB().Create(&logRow).Error; err != nil {
				t.Fatal(err)
			}
			trigger := "manual"
			if mode == "schedule" || mode == "echo_mismatch" || mode == "passive_hint" {
				trigger = mode
			}
			jobID, err := op.ModelAuditEnqueue(baseCtx, op.ModelAuditEnqueueInput{
				ChannelID: channel.ID, Models: []string{"gpt-4o"}, Probes: []string{"liveness"}, LogID: logRow.ID, Trigger: trigger,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, results, err := op.ModelAuditJobDetail(baseCtx, jobID)
			if err != nil || len(results) != 1 {
				t.Fatalf("detail: %v results=%d", err, len(results))
			}
			var canceledAfterResponse atomic.Bool
			if mode == "response_returned" || mode == "retry_cancel_at_write" {
				// Cancel after the outcome decision, immediately before persistence. This
				// deterministically exercises shutdown's response/write and retry/write races.
				const callback = "audit_cancel_before_finish"
				if err := db.GetDB().Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
					values, ok := tx.Statement.Dest.(map[string]any)
					if ok && tx.Statement.Table == "model_audit_results" && ((mode == "response_returned" && values["status"] == model.AuditResultDone) || (mode == "retry_cancel_at_write" && values["status"] == model.AuditResultPending)) {
						canceledAfterResponse.Store(true)
						cancel()
					}
				}); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.GetDB().Callback().Update().Remove(callback) }()
			}
			started := time.Now()
			New(Dependencies{}).RunOne(ctx, &results[0])
			if calls.Load() == 0 || ((mode == "response_returned" || mode == "send_canceled") && calls.Load() != 1) {
				t.Fatalf("expected a real send and no extra sends after cancellation, got %d", calls.Load())
			}
			var row model.ModelAuditResult
			if err := db.GetDB().First(&row, results[0].ID).Error; err != nil {
				t.Fatal(err)
			}
			if row.Attempt != 1 || row.Report == "" {
				t.Fatalf("paid evidence lost: %+v", row)
			}
			if err := db.GetDB().First(&logRow, logRow.ID).Error; err != nil {
				t.Fatal(err)
			}
			var job model.ModelAuditJob
			if err := db.GetDB().First(&job, jobID).Error; err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "response_returned":
				if !canceledAfterResponse.Load() || ctx.Err() == nil {
					t.Fatal("response/cancel race not exercised")
				}
				if row.Status != model.AuditResultDone || row.FinishedAt == nil || row.NextRetryAt != nil || logRow.ModelAuditReport != row.Report || logRow.ModelAuditVerdict == "" || job.Finished != 1 {
					t.Fatalf("cancellation lost done/backfill/progress: result=%+v log=%+v job=%+v", row, logRow, job)
				}
			case "send_canceled":
				if ctx.Err() == nil || row.Status != model.AuditResultFailed || row.FinishedAt == nil || row.NextRetryAt != nil || !strings.Contains(row.ErrorMsg, "不自动重跑") || job.Finished != 1 || logRow.ModelAuditVerdict != "" {
					t.Fatalf("interrupted send not terminal/evidence-only: result=%+v job=%+v", row, job)
				}
			case "schedule", "echo_mismatch", "passive_hint":
				if row.Status != model.AuditResultFailed || row.NextRetryAt != nil || row.ErrorMsg == "" || job.Finished != 1 || logRow.ModelAuditVerdict != "" {
					t.Fatalf("automatic failure must finish without re-buying: %+v", row)
				}
			case "normal_retry", "retry_cancel_at_write":
				if mode == "retry_cancel_at_write" && (!canceledAfterResponse.Load() || ctx.Err() == nil) {
					t.Fatal("retry/write cancellation race not exercised")
				}
				if row.Status != model.AuditResultPending || row.NextRetryAt == nil || row.NextRetryAt.Before(started.Add(op.AuditRetryBackoff(1))) || row.FinishedAt != nil || job.Finished != 0 || logRow.ModelAuditVerdict != "" {
					t.Fatalf("ordinary failure lost existing backoff semantics: result=%+v job=%+v", row, job)
				}
			}
		})
	}
}
