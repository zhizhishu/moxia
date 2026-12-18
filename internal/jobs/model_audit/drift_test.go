package model_audit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/modelverify/drift"
	"github.com/zhizhishu/moxia/internal/op"
)

type driftAskFunc func(context.Context, modelverify.Ask) (modelverify.Response, error)

func (f driftAskFunc) Ask(ctx context.Context, a modelverify.Ask) (modelverify.Response, error) {
	return f(ctx, a)
}

func TestDriftSameRequestNoReplacementAndNoReasoningLeak(t *testing.T) {
	rep := model.DriftRunReport{Repeats: 2, PlannedCalls: 24, WantLogprobs: true}
	calls, writes := 0, 0
	fake := driftAskFunc(func(ctx context.Context, a modelverify.Ask) (modelverify.Response, error) {
		q := drift.Suite()[calls%12]
		if a.Prompt != q.Prompt || a.Temperature == nil || *a.Temperature != 0 || a.MaxTokens == nil || *a.MaxTokens != q.MaxTokens || a.WantTopLogprobs != 5 || writes != 2*calls+1 {
			t.Fatalf("ask before reservation or wrong params: %+v (%d writes)", a, writes)
		}
		calls++
		switch calls {
		case 1:
			return modelverify.Response{Content: "private-reasoning", ContentFromReasoning: true}, nil
		case 2:
			return modelverify.Response{Content: "2", FinishReason: "length"}, nil
		case 3:
			return modelverify.Response{LogprobsStatus: "unsupported_upstream"}, errors.New("do not persist raw upstream errors")
		default:
			return modelverify.Response{Content: "", LogprobsStatus: "unsupported_protocol"}, nil
		}
	})
	err := executeDrift(context.Background(), &rep, fake, func(p model.DriftRunReport) error {
		writes++
		if len(p.Items) != p.StartedCalls || p.StartedCalls != (writes+1)/2 {
			t.Fatal("ledger", writes, p)
		}
		if writes%2 == 1 && (!p.Items[p.StartedCalls-1].Failed || p.Items[p.StartedCalls-1].Reason != "outcome_unconfirmed") {
			t.Fatal("missing reservation evidence")
		}
		return nil
	})
	stats := drift.SummarizeRun(rep.Items, true)
	if err != nil || calls != 24 || writes != 48 || stats.Total != 24 || stats.Failed != 1 || stats.Truncated != 1 || stats.Invalid != 23 || stats.MeanCoarseEntropy != nil {
		t.Fatalf("run %d/%d %+v: %v", calls, writes, stats, err)
	}
	b, _ := json.Marshal(rep)
	if strings.Contains(string(b), "private-reasoning") || strings.Contains(string(b), "raw upstream") {
		t.Fatalf("unexpected private evidence in report")
	}
}

func TestDriftNeverSendsAfterRefusedReservation(t *testing.T) {
	rep := model.DriftRunReport{Repeats: 1, PlannedCalls: 12}
	calls := 0
	err := executeDrift(context.Background(), &rep, driftAskFunc(func(_ context.Context, a modelverify.Ask) (modelverify.Response, error) {
		if a.WantTopLogprobs != 0 || a.Temperature == nil || *a.Temperature != 0 {
			t.Fatal(a)
		}
		calls++
		return modelverify.Response{}, nil
	}), func(p model.DriftRunReport) error {
		if p.StartedCalls == 2 {
			return context.Canceled
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || calls != 1 || len(rep.Items) != 1 || rep.StartedCalls != 1 || rep.Items[0].Logprobs != nil {
		t.Fatalf("unreserved calls: %d, %+v, %v", calls, rep, err)
	}
}

func TestDriftWorkerDispatchAndCancelAtQuestionBoundary(t *testing.T) {
	ctx := auditTestDB(t)
	if err := op.SettingSetString(model.SettingKeyModelAuditDriftEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	ch := model.Channel{Name: "drift-offline", Enabled: true, Model: "target"}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	a, err := op.ModelAuditEnqueueDrift(ctx, ch.ID, "target", 1, true, drift.SuiteID)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	w := New(Dependencies{DriftNewSender: func(_ model.Channel, name, endpoint string) (modelverify.Sender, error) {
		if name != "target" || endpoint != "openai_chat" {
			t.Fatal(name, endpoint)
		}
		return driftAskFunc(func(_ context.Context, _ modelverify.Ask) (modelverify.Response, error) {
			calls++
			if err := op.ModelAuditJobCancel(ctx, a.JobID); err != nil {
				t.Fatal(err)
			}
			return modelverify.Response{Content: "", LogprobsStatus: "not_returned"}, nil
		}), nil
	}})
	w.tick(ctx)
	w.tick(ctx)
	j, rows, err := op.ModelAuditJobDetail(ctx, a.JobID)
	if err != nil || len(rows) != 1 || j.Status != model.AuditJobCanceled || calls != 1 {
		t.Fatalf("cancel failed: calls=%d %+v %v", calls, j, err)
	}
	var rep model.DriftRunReport
	if err = json.Unmarshal([]byte(rows[0].Report), &rep); err != nil || rep.Execution != "canceled" || rep.StartedCalls != 1 || rep.Summary.Invalid != 1 || rep.Summary.Total != 1 || rep.Summary.MeanCoarseEntropy != nil {
		t.Fatalf("canceled evidence: %+v %v", rep, err)
	}
}
