package creative_audit

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/model"
)

func testService() *Service {
	return New(func(int, string) (func(), bool) { return func() {}, true })
}

func awaitRun(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not join after cancellation")
	}
}

func TestRunRequiresSharedGate(t *testing.T) {
	if err := New(nil).Run(t.Context()); err == nil {
		t.Fatal("missing shared slot provider must reject startup")
	}
}

func TestRunCanceledDoesNotReclaim(t *testing.T) {
	s := testService()
	s.reclaim = func(context.Context, time.Time) (int64, error) {
		t.Fatal("canceled startup reclaimed rows")
		return 0, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRunIdleCancellation(t *testing.T) {
	s := testService()
	ready := make(chan struct{})
	s.reclaim = func(context.Context, time.Time) (int64, error) {
		close(ready)
		return 0, nil
	}
	s.claim = func(context.Context) (*model.ModelAuditCreative, error) {
		t.Error("idle lane should not claim before its first tick")
		return nil, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	<-ready
	cancel()
	awaitRun(t, done)
}

func TestRunJoinsInFlightCleanup(t *testing.T) {
	s := testService()
	s.pollInterval = time.Millisecond
	s.reclaim = func(context.Context, time.Time) (int64, error) { return 0, nil }
	var claims atomic.Int32
	s.claim = func(context.Context) (*model.ModelAuditCreative, error) {
		claims.Add(1)
		return &model.ModelAuditCreative{ID: 1}, nil
	}
	entered := make(chan struct{})
	cleaning := make(chan struct{})
	releaseCleanup := make(chan struct{})
	s.execute = func(ctx context.Context, _ *model.ModelAuditCreative) {
		close(entered)
		<-ctx.Done()
		close(cleaning)
		<-releaseCleanup
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	<-entered
	cancel()
	<-cleaning
	select {
	case <-done:
		t.Error("Run returned before in-flight cleanup joined")
	default:
	}
	close(releaseCleanup)
	awaitRun(t, done)
	if claims.Load() != 1 {
		t.Fatalf("claimed %d rows after cancellation", claims.Load())
	}
}

func TestRunPanicBackoffCancellation(t *testing.T) {
	s := testService()
	s.pollInterval = time.Millisecond
	s.restartBackoff = time.Hour
	var reclaims atomic.Int32
	s.reclaim = func(context.Context, time.Time) (int64, error) { reclaims.Add(1); return 0, nil }
	s.claim = func(context.Context) (*model.ModelAuditCreative, error) { panic("claim panic") }
	stopped := make(chan bool, 1)
	s.lane = func(ctx context.Context) bool {
		panicked := s.runLane(ctx)
		stopped <- panicked
		return panicked
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	if !<-stopped {
		t.Error("lane failed to report recovered panic")
	}
	cancel()
	awaitRun(t, done)
	if reclaims.Load() != 1 {
		t.Fatalf("reclaimed %d times, want startup only", reclaims.Load())
	}
}

func TestSlotWaitCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	s := New(func(int, string) (func(), bool) {
		calls++
		cancel()
		return func() {}, false
	})
	if _, ok := s.waitForSlot(ctx, 1, "upstream"); ok || calls != 1 {
		t.Fatalf("slot wait: ok=%v calls=%d", ok, calls)
	}
}

func TestRestartBackoffAndPanicSummary(t *testing.T) {
	if got := nextBackoff(creativeLaneRestartBackoff); got != 10*time.Second {
		t.Fatalf("first backoff doubled to %s", got)
	}
	if got := nextBackoff(creativeLaneRestartMaxBackoff); got != creativeLaneRestartMaxBackoff {
		t.Fatalf("backoff exceeded cap: %s", got)
	}
	if creativePanicSummary(" ") != "unknown" || len([]rune(creativePanicSummary(strings.Repeat("图", 201)))) != 201 {
		t.Fatal("panic summary lost empty/200-rune truncation behavior")
	}
}
