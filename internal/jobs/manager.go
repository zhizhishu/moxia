// Package jobs owns the lifecycle of application background workers. Execution
// packages do not depend on HTTP handlers or the periodic task registry.
package jobs

import (
	"context"
	"sync"

	"github.com/zhizhishu/octopus/internal/utils/safe"
)

// Job is a blocking worker. Run must observe cancellation and join its own
// child goroutines before returning. A manager starts each job once per run.
type Job struct {
	Name string
	Run  func(context.Context)
}

// Manager cancels all workers together and joins them before Stop returns.
// The zero value is an empty manager; construct a configured one with New.
// Start and Stop are safe to call repeatedly or concurrently.
type Manager struct {
	mu     sync.Mutex
	jobs   []Job
	cancel context.CancelFunc
	done   chan struct{}
}

func New(workers ...Job) *Manager {
	return &Manager{jobs: append([]Job(nil), workers...)}
}

// Start launches the configured workers under parent. Calling Start while a
// run is active is a no-op, even if its parent has already been canceled; Stop
// joins that run before another Start can launch a replacement.
func (m *Manager) Start(parent context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	m.cancel = cancel
	m.done = make(chan struct{})
	var wg sync.WaitGroup
	for _, worker := range m.jobs {
		if worker.Run == nil {
			continue
		}
		worker := worker
		wg.Add(1)
		safe.SafeGo(worker.Name, func() {
			defer wg.Done()
			worker.Run(ctx)
		})
	}
	done := m.done
	safe.SafeGo("background-jobs-join", func() {
		wg.Wait()
		close(done)
	})
}

// Stop cancels and joins the current run. Register it after database/cache
// cleanup callbacks in a LIFO shutdown registry, so workers finish first.
// Workers must not call Start or Stop on their own manager.
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil {
		return
	}
	m.cancel()
	<-m.done
	m.cancel = nil
	m.done = nil
}
