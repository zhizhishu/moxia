package batchimage

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

type partialLayerResults struct{ fakeProvider }

func (p *partialLayerResults) OpenResult(context.Context, ResultRequest) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(p.body), iotest.ErrReader(errors.New("fixture: interrupted index")))), nil
}

// Go through the real result reader and worker. Interrupt the upstream stream
// after two rows, then cancel before any completed-job aggregate was written.
func TestMX10WorkerPartialLayerIndexThenCancel(t *testing.T) {
	testPartialLayerIndexThenCancel(t, 3, 2)
}

// Two successful rows but only one billable artifact: counting rows would
// give the wrong final wallet even though indexing itself was correct.
func TestMX11WorkerPreviewSuccessIsNotABillableUnit(t *testing.T) {
	testPartialLayerIndexThenCancel(t, 1, 1)
}

func testPartialLayerIndexThenCancel(t *testing.T, layerCount, wantUnits int) {
	t.Helper()
	ctx := setupBatchImageServiceTest(t)
	uid := seedBatchImageUser(t, ctx, 100)
	balance := func() float64 {
		var user model.User
		if err := db.GetDB().WithContext(ctx).Select("balance").First(&user, uid).Error; err != nil {
			t.Fatal(err)
		}
		return user.Balance
	}
	start := balance()
	job := &model.BatchImageJob{
		BatchID: op.BatchImageNewID(), Provider: model.BatchImageProviderGeminiAPI, Status: model.BatchImageJobStatusQueued,
		OwnerUserID: uid, RequestModel: "m", Model: "m", ItemCount: 3, HoldAmount: 7, UnitPriceSnapshot: 1,
		RequestJSON: `{"task":"SVG_LAYERING","items":[{"custom_id":"layers","output_count":2},{"custom_id":"preview","output_count":2},{"custom_id":"later","output_count":3}]}`,
	}
	var items []model.BatchImageItem
	for _, k := range []string{"layers", "preview", "later"} {
		items = append(items, model.BatchImageItem{BatchID: job.BatchID, CustomID: k, Status: model.BatchImageItemStatusPending})
	}
	if err := op.BatchImageCreateFunded(ctx, job, items); err != nil {
		t.Fatal(err)
	}
	held := balance()
	if start != 100 || start-held != 7 || job.ActualDebit != start-held || job.ChargeReceipt == nil {
		t.Fatalf("bad hold: start=%v held=%v debit=%v receipt=%v", start, held, job.ActualDebit, job.ChargeReceipt)
	}
	if ok, err := op.BatchImageStatusCAS(ctx, job.ID, job.Status, model.BatchImageJobStatusIndexing, nil); err != nil || !ok {
		t.Fatalf("index start: %v %v", ok, err)
	}
	job.Status = model.BatchImageJobStatusIndexing
	png := `{"imageMetadata":{"role":"PREVIEW"},"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAADUlEQVR4AQECAP3/AAAAAgABfgUN0gAAAABJRU5ErkJggg=="}}`
	// PHN2Zy8+ decodes to <svg/>; QQ== is just "A", not deliverable SVG.
	svg := `{"inlineData":{"mimeType":"image/svg+xml","data":"PHN2Zy8+"}}`
	line := func(k, parts string) string {
		return `{"key":"` + k + `","response":{"candidates":[{"content":{"parts":[` + parts + `]}}]}}` + "\n"
	}
	provider := &partialLayerResults{fakeProvider{body: line("layers", png+strings.Repeat(","+svg, layerCount)) + line("preview", png)}}
	w := NewWorker(&Service{})
	if err := w.indexOne(ctx, job, provider, ChannelContext{}); err == nil {
		t.Fatal("expected the interrupted index to remain nonterminal")
	}
	if ok, err := op.BatchImageStatusCAS(ctx, job.ID, job.Status, model.BatchImageJobStatusCancelled, nil); !ok || err != nil {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	if _, err := op.BatchImageSettleBilling(ctx, job.ID, uid); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]int{"layers": wantUnits, "preview": 0} {
		i, err := op.BatchImageItemGet(ctx, job.BatchID, k)
		if err != nil || i == nil || i.Status != model.BatchImageItemStatusSuccess || i.BillableUnits == nil || *i.BillableUnits != want {
			t.Fatalf("wrong indexed units for %s: %+v %v", k, i, err)
		}
	}
	got := reloadBatchImageJob(t, ctx, job.BatchID)
	if got.ChargedAmount != float64(wantUnits) || got.RefundedAmount != 7-float64(wantUnits) || got.SuccessCount != 2 {
		t.Fatalf("wrong interrupted-layer settlement: %+v", got)
	}
	if final := balance(); start-final != got.ChargedAmount || final-held != got.RefundedAmount || got.SettlementReceipt == nil {
		t.Fatalf("wallet and settlement differ: start=%v held=%v final=%v job=%+v", start, held, final, got)
	}
}
