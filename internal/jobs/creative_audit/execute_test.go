package creative_audit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func setupCreativeDB(t *testing.T) {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "creative.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestInFlightCancellationSettlesAndReleasesSharedSlot(t *testing.T) {
	setupCreativeDB(t)
	entered := make(chan struct{}, 1)
	stopUpstream := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-stopUpstream:
		}
	}))
	t.Cleanup(func() { close(stopUpstream); upstream.Close() })
	channel := model.Channel{
		Name: "cancel-send", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: "m",
		BaseUrls: []model.BaseUrl{{URL: upstream.URL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "test-key"}},
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatal(err)
	}
	row := model.ModelAuditCreative{RoundID: "in-flight", ChannelID: channel.ID, Model: "m",
		Prompt: op.CreativePelicanPrompt, Status: model.CreativePending, CreatedAt: time.Now()}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	claimed, err := op.ModelAuditCreativeClaimNext(t.Context())
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	released := make(chan struct{})
	s := New(func(id int, upstreamModel string) (func(), bool) {
		if id != channel.ID || upstreamModel != "m" {
			t.Error("slot identity differs from upstream send")
		}
		return func() { close(released) }, true
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { s.ExecuteClaimed(ctx, claimed); close(done) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("creative send did not reach local upstream")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("creative send/cleanup did not join after cancellation")
	}
	select {
	case <-released:
	default:
		t.Fatal("shared slot not released before execution returned")
	}
	var got model.ModelAuditCreative
	if err := db.GetDB().First(&got, row.ID).Error; err != nil || got.Status != model.CreativeFailed || got.FinishedAt == nil {
		t.Fatalf("in-flight interruption not persisted: %+v err=%v", got, err)
	}
}

func TestCreativeUnsentReasonKeepsPriorAttemptHistory(t *testing.T) {
	if got := creativeUnsentReason(&model.ModelAuditCreative{}, "渠道不可用，本次未发"); got != "渠道不可用，本次未发" {
		t.Fatalf("first attempt reason changed: %q", got)
	}
	got := creativeUnsentReason(&model.ModelAuditCreative{RetryCount: 1}, "剩余执行时间不足，本次未发")
	if !strings.Contains(got, "剩余执行时间不足，本次未发") || !strings.Contains(got, "此前尝试已发出") {
		t.Fatalf("retry unsent reason lost prior attempt history: %q", got)
	}
}

func TestCanceledClaimFinishesWithoutResend(t *testing.T) {
	setupCreativeDB(t)
	row := model.ModelAuditCreative{RoundID: "cancel", Model: "m", Status: model.CreativePending, CreatedAt: time.Now()}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	claimed, err := op.ModelAuditCreativeClaimNext(t.Context())
	if err != nil || claimed == nil || claimed.ID != row.ID {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if next, err := op.ModelAuditCreativeClaimNext(t.Context()); err != nil || next != nil {
		t.Fatalf("running row claimed twice: %v %v", next, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := New(func(int, string) (func(), bool) {
		t.Error("canceled row reached shared slot / send path")
		return func() {}, true
	})
	s.ExecuteClaimed(ctx, claimed)
	var got model.ModelAuditCreative
	if err := db.GetDB().First(&got, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != model.CreativeFailed || got.FinishedAt == nil || !strings.Contains(got.Error, "不自动重发") {
		t.Fatalf("canceled claim not settled: %+v", got)
	}
	if n, err := op.ModelAuditCreativeReclaim(t.Context(), time.Now()); err != nil || n != 0 {
		t.Fatalf("settled row reclaimed: n=%d err=%v", n, err)
	}
	if err := op.ModelAuditCreativeFinish(t.Context(), row.ID, op.CreativeOutcome{Status: model.CreativeDone}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().First(&got, row.ID).Error; err != nil || got.Status != model.CreativeFailed {
		t.Fatalf("late finish overwrote terminal CAS: status=%s err=%v", got.Status, err)
	}
	if next, err := op.ModelAuditCreativeClaimNext(t.Context()); err != nil || next != nil {
		t.Fatalf("canceled row requeued: %v %v", next, err)
	}
}
