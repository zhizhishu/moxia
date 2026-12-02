package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func waitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("worker lifecycle timed out")
	}
}

func TestManagerStopCancelsAndJoins(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	m := New(Job{Name: "test", Run: func(ctx context.Context) {
		calls.Add(1)
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release
	}})
	m.Start(context.Background())
	waitSignal(t, started)
	m.Start(context.Background())
	stopped := make(chan struct{})
	go func() {
		m.Stop()
		close(stopped)
	}()
	waitSignal(t, canceled)
	select {
	case <-stopped:
		t.Error("Stop returned before worker cleanup")
	default:
	}
	close(release)
	waitSignal(t, stopped)
	m.Stop()
	if got := calls.Load(); got != 1 {
		t.Fatalf("worker calls = %d, want 1", got)
	}
}

func TestManagerParentCancellationAndRestart(t *testing.T) {
	started := make(chan struct{}, 2)
	finished := make(chan struct{}, 2)
	m := New(Job{Name: "test", Run: func(ctx context.Context) {
		started <- struct{}{}
		<-ctx.Done()
		finished <- struct{}{}
	}})
	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)
	waitSignal(t, started)
	cancel()
	waitSignal(t, finished)
	m.Stop()
	m.Start(context.Background())
	waitSignal(t, started)
	m.Stop()
	waitSignal(t, finished)
}

func TestEmptyManagerLifecycle(t *testing.T) {
	var m Manager
	m.Stop()
	m.Start(context.Background())
	m.Stop()
}
