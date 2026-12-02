package model_audit

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// A terminal result write failure must not update job progress OR backfill a log.
// A separate DB trigger detects progress invocation even if finished stays zero.
func TestTerminalWriteFailureStopsProgressAndBackfill(t *testing.T) {
	ctx := auditTestDB(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"audit","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`))
	}))
	t.Cleanup(upstream.Close)
	channel := model.Channel{
		Name: "terminal-failure", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: "gpt-4o",
		BaseUrls: []model.BaseUrl{{URL: upstream.URL}}, Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "k"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	logRow := model.RelayLog{ID: 424242, ChannelId: channel.ID}
	if err := db.GetDB().Create(&logRow).Error; err != nil {
		t.Fatal(err)
	}
	jobID, err := op.ModelAuditEnqueue(ctx, op.ModelAuditEnqueueInput{
		ChannelID: channel.ID, Models: []string{"gpt-4o"}, Probes: []string{"liveness"}, LogID: logRow.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, results, err := op.ModelAuditJobDetail(ctx, jobID)
	if err != nil || len(results) != 1 {
		t.Fatalf("detail: %v results=%d", err, len(results))
	}
	for _, sql := range []string{
		`CREATE TABLE audit_progress_calls (id INTEGER)`,
		`CREATE TRIGGER record_audit_progress AFTER UPDATE ON model_audit_jobs BEGIN INSERT INTO audit_progress_calls VALUES (1); END;`,
		`CREATE TRIGGER fail_audit_terminal BEFORE UPDATE ON model_audit_results WHEN NEW.status IN ('done','failed','skipped') BEGIN SELECT RAISE(ABORT, 'injected terminal failure'); END;`,
	} {
		if err := db.GetDB().Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	New(Dependencies{}).RunOne(ctx, &results[0])
	if calls.Load() == 0 {
		t.Fatal("test did not exercise a real probe response and done/backfill path")
	}
	var progressCalls int64
	if err := db.GetDB().Table("audit_progress_calls").Count(&progressCalls).Error; err != nil {
		t.Fatal(err)
	}
	if progressCalls != 0 {
		t.Fatalf("progress ran after failed terminal write: %d", progressCalls)
	}
	var got model.ModelAuditResult
	if err := db.GetDB().First(&got, results[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != model.AuditResultRunning {
		t.Fatalf("terminal failure was not exercised: status=%q error=%q", got.Status, got.ErrorMsg)
	}
	if err := db.GetDB().First(&logRow, logRow.ID).Error; err != nil {
		t.Fatal(err)
	}
	if logRow.ModelAuditVerdict != "" {
		t.Fatalf("failed persistence backfilled log: %q", logRow.ModelAuditVerdict)
	}
}
