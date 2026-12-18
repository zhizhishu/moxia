// Package creative_audit owns the serial creative/Pelican execution lane.
package creative_audit

import (
	"context"
	"errors"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

const (
	creativePollInterval          = 3 * time.Second
	creativeSlotWait              = 30 * time.Second
	creativeLaneRestartBackoff    = 5 * time.Second
	creativeLaneRestartMaxBackoff = 5 * time.Minute
	creativeLaneHealthyAfter      = time.Minute
	creativeCleanupTimeout        = 5 * time.Second
)

// AcquireSlot must be the same process-wide (channel, upstream model) gate used
// by model audits. A nil callback is a wiring error, never an independent gate.
type AcquireSlot func(int, string) (func(), bool)

type Service struct {
	acquireSlot AcquireSlot
	running     atomic.Bool
	ctrl        controls
	wake        chan struct{}
	nextDue     func(context.Context) (*time.Time, error)
	// Private seams keep lifecycle checks local without changing persistence APIs.
	reclaim        func(context.Context, time.Time) (int64, error)
	claim          func(context.Context) (*model.ModelAuditCreative, error)
	execute        func(context.Context, *model.ModelAuditCreative)
	lane           func(context.Context) bool
	pollInterval   time.Duration
	restartBackoff time.Duration
}

func New(acquireSlot func(int, string) (func(), bool)) *Service {
	s := &Service{
		acquireSlot:    acquireSlot,
		wake:           make(chan struct{}, 1),
		nextDue:        op.ModelAuditCreativeNextDueTime,
		reclaim:        op.ModelAuditCreativeReclaim,
		claim:          op.ModelAuditCreativeClaimNext,
		pollInterval:   creativePollInterval,
		restartBackoff: creativeLaneRestartBackoff,
	}
	s.execute = s.ExecuteClaimed
	s.lane = s.runLane
	return s
}

// Run blocks through lane shutdown and owned-row cleanup. It launches no
// goroutines, so returning is also the join boundary for the lifecycle manager.
func (s *Service) Run(ctx context.Context) error {
	if s.acquireSlot == nil {
		return errors.New("creative audit requires shared AcquireSlot")
	}
	if !s.running.CompareAndSwap(false, true) {
		return errors.New("creative audit service already running")
	}
	defer s.running.Store(false)
	if ctx.Err() != nil {
		return nil
	}
	// Reclaim only once on startup, never on a lane restart: interrupted sends
	// may already have cost money and must not be requeued.
	if n, err := s.reclaim(ctx, time.Now()); err != nil {
		log.Warnf("creative reclaim failed: %v", err)
	} else if n > 0 {
		log.Warnf("creative reclaimed %d interrupted item(s)", n)
	}
	backoff := s.restartBackoff
	for ctx.Err() == nil {
		started := time.Now()
		panicked := s.lane(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) >= creativeLaneHealthyAfter {
			backoff = s.restartBackoff
		}
		log.Warnf("creative lane stopped (panic=%v), restarting in %s", panicked, backoff)
		if !wait(ctx, backoff) {
			return nil
		}
		backoff = nextBackoff(backoff)
	}
	return nil
}

func nextBackoff(backoff time.Duration) time.Duration {
	backoff *= 2
	if backoff > creativeLaneRestartMaxBackoff {
		return creativeLaneRestartMaxBackoff
	}
	return backoff
}

func (s *Service) runLane(ctx context.Context) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			log.Errorf("creative lane panicked: %v\n%s", r, debug.Stack())
		}
	}()
	delay := s.pollInterval
	for {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-s.wake:
			timer.Stop()
		case <-timer.C:
		}
		delay = s.pollInterval
		for ctx.Err() == nil {
			row, err := s.claim(ctx)
			if err != nil || row == nil {
				break
			}
			// ExecuteClaimed settles even a claim racing with cancellation.
			s.execute(ctx, row)
		}
		if ctx.Err() == nil && s.nextDue != nil {
			if due, err := s.nextDue(ctx); err == nil && due != nil {
				delay = min(delay, max(50*time.Millisecond, time.Until(*due)))
			}
		}
	}
}

func wait(ctx context.Context, duration time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}
