package model_audit

import (
	"context"
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/modelverify/numberdist"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

type sampleSender struct {
	ask func(context.Context, modelverify.Ask) (modelverify.Response, error)
}

func (s sampleSender) Ask(ctx context.Context, ask modelverify.Ask) (modelverify.Response, error) {
	return s.ask(ctx, ask)
}

func TestHlwyFinishFailureStillRecordsSpendSummary(t *testing.T) {
	ctx := auditTestDB(t)
	// Keep summaries observable in memory without introducing a DB log flusher.
	if err := op.SettingSetString(model.SettingKeyRelayLogKeepEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(model.SettingKeyModelAuditHlwyEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	channel := model.Channel{Name: "hlwy-finish-failure", Enabled: true, Model: "gpt-x", Type: outbound.OutboundTypeOpenAIChat}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	builtins, err := numberdist.LoadBuiltins()
	if err != nil || len(builtins) == 0 {
		t.Fatalf("builtins: %v", err)
	}
	jobID, err := op.ModelAuditEnqueue(ctx, op.ModelAuditEnqueueInput{
		ChannelID: channel.ID, Models: []string{"gpt-x"}, Kind: model.AuditKindHlwy,
		Hlwy: &op.HlwyEnqueueInput{Samples: model.HlwyDefaultSamples, BaselineID: builtins[0].ID, ProtocolID: numberdist.ProtocolID},
	})
	if err != nil {
		t.Fatal(err)
	}
	job, results, err := op.ModelAuditJobDetail(ctx, jobID)
	if err != nil || len(results) != 1 {
		t.Fatalf("detail: %v results=%d", err, len(results))
	}
	if err := db.GetDB().Exec(`CREATE TRIGGER fail_hlwy_finish BEFORE UPDATE ON model_audit_results WHEN NEW.status IN ('done','failed','skipped') BEGIN SELECT RAISE(ABORT, 'injected finish failure'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	worker := New(Dependencies{HlwyNewSender: func(model.Channel, string, string) (modelverify.Sender, error) {
		return sampleSender{ask: func(context.Context, modelverify.Ask) (modelverify.Response, error) {
			calls++
			return modelverify.Response{Content: "217", Usage: modelverify.Usage{Input: 11, Completion: 7}}, nil
		}}, nil
	}})
	worker.RunHlwy(ctx, &results[0], job)
	if calls != model.HlwyDefaultSamples {
		t.Fatalf("calls=%d", calls)
	}
	var row model.ModelAuditResult
	if err := db.GetDB().First(&row, results[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != model.AuditResultRunning {
		t.Fatalf("finish failure not exercised: %s", row.Status)
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	summaries := 0
	for _, entry := range logs {
		if entry.ChannelId != channel.ID || entry.ChannelName != channel.Name || entry.RequestEndpoint != "hlwy_sampling" {
			continue
		}
		summaries++
		if entry.InputTokens != calls*11 || entry.OutputTokens != calls*7 || entry.TotalAttempts != 1 {
			t.Fatalf("summary lost usage or counted slots as retries: %+v", entry)
		}
	}
	if summaries != 1 {
		t.Fatalf("finish failure must retain one spend summary, got %d", summaries)
	}
}

func TestHlwyRunJoinsOnCancellation(t *testing.T) {
	baseCtx := auditTestDB(t)
	if err := op.SettingSetString(model.SettingKeyRelayLogKeepEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(model.SettingKeyModelAuditHlwyEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	channel := model.Channel{Name: "hlwy-cancel", Enabled: true, Model: "gpt-x", Type: outbound.OutboundTypeOpenAIChat}
	if err := op.ChannelCreate(&channel, baseCtx); err != nil {
		t.Fatal(err)
	}
	builtins, err := numberdist.LoadBuiltins()
	if err != nil || len(builtins) == 0 {
		t.Fatalf("builtins: %v", err)
	}
	jobID, err := op.ModelAuditEnqueue(baseCtx, op.ModelAuditEnqueueInput{
		ChannelID: channel.ID, Models: []string{"gpt-x"}, Kind: model.AuditKindHlwy,
		Hlwy: &op.HlwyEnqueueInput{Samples: model.HlwyDefaultSamples, BaselineID: builtins[0].ID, ProtocolID: numberdist.ProtocolID},
	})
	if err != nil {
		t.Fatal(err)
	}
	job, results, err := op.ModelAuditJobDetail(baseCtx, jobID)
	if err != nil || len(results) != 1 {
		t.Fatalf("detail: %v results=%d", err, len(results))
	}
	ctx, cancel := context.WithCancel(baseCtx)
	defer cancel()
	calls := 0
	worker := New(Dependencies{HlwyNewSender: func(model.Channel, string, string) (modelverify.Sender, error) {
		return sampleSender{ask: func(context.Context, modelverify.Ask) (modelverify.Response, error) {
			calls++
			cancel() // Already-sent evidence must settle, but the next slot must not run.
			return modelverify.Response{Content: "217"}, nil
		}}, nil
	}})
	done := make(chan struct{})
	go func() { worker.RunHlwy(ctx, &results[0], job); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("canceled worker did not settle and join")
	}
	if calls != 1 {
		t.Fatalf("cancellation sent extra slots: %d", calls)
	}
	var row model.ModelAuditResult
	if err := db.GetDB().First(&row, results[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	report, err := model.ParseHlwyReport(row.Report)
	if err != nil {
		t.Fatal(err)
	}
	bc := report.BaselineComparison
	if row.Status != model.AuditResultFailed || bc.Execution != model.HlwyExecutionInterrupted || bc.Counts.Valid != 1 || bc.Counts.Unresolved != 0 {
		t.Fatalf("cancellation lost evidence or failed to terminate: status=%s ledger=%+v", row.Status, bc)
	}
	logs, err := op.RelayLogList(baseCtx, nil, nil, 1, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	summaries := 0
	for _, entry := range logs {
		if entry.ChannelName == channel.Name && entry.RequestEndpoint == "hlwy_sampling" {
			summaries++
		}
	}
	if summaries != 1 {
		t.Fatalf("canceled run lost summary: got %d", summaries)
	}
}
