package model_audit

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify/behavior"
	"github.com/zhizhishu/octopus/internal/op"
)

func auditTestDB(t *testing.T) context.Context {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "audit.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	return context.Background()
}

func TestPendingOnlyDueWork(t *testing.T) {
	ctx := auditTestDB(t)
	if Pending(ctx) {
		t.Fatal("empty queue is pending")
	}
	later := time.Now().Add(time.Hour)
	row := model.ModelAuditResult{JobID: 1, Status: model.AuditResultPending, NextRetryAt: &later}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if Pending(ctx) {
		t.Fatal("backoff row must not be due")
	}
	if err := db.GetDB().Model(&row).Update("next_retry_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if !Pending(ctx) {
		t.Fatal("overdue row must be due")
	}
	if err := db.GetDB().Model(&row).Update("status", model.AuditResultRunning).Error; err != nil {
		t.Fatal(err)
	}
	if Pending(ctx) {
		t.Fatal("running row must not be pending")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if Pending(canceled) {
		t.Fatal("canceled read must not report work")
	}
}

func TestRunReturnsOnCancellationWithoutPolling(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run failed to return on cancellation")
	}
}

func TestSlotReleaseCannotReleaseLaterOwner(t *testing.T) {
	first, ok := AcquireSlot(987654, t.Name())
	if !ok {
		t.Fatal("first acquisition refused")
	}
	first()
	second, ok := AcquireSlot(987654, t.Name())
	if !ok {
		t.Fatal("second acquisition refused")
	}
	defer second()
	first()
	if release, ok := AcquireSlot(987654, t.Name()); ok {
		release()
		t.Fatal("stale release freed later owner")
	}
}

func TestProbeCSVAndTimeoutCompatibility(t *testing.T) {
	if got := parseAuditProbesOrEmpty(" "); len(got) != len(behavior.DefaultProbes()) {
		t.Fatalf("empty defaults: %v", got)
	}
	if got := parseAuditProbesOrEmpty("signature,tokenizer_baseline"); len(got) != 0 {
		t.Fatalf("retired CSV bought defaults: %v", got)
	}
	if got := parseAuditProbesOrEmpty("signature,liveness"); len(got) != 1 || got[0] != behavior.ProbeLiveness {
		t.Fatalf("mixed CSV: %v", got)
	}
	if got := RunTimeout(999999, nil); got != time.Duration(op.AuditMaxTimeoutSeconds)*time.Second {
		t.Fatalf("uncapped timeout: %v", got)
	}
}
