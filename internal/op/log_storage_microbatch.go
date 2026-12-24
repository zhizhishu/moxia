package op

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

const (
	reclaimStartPages = 32
	reclaimMaxPages   = 256
	reclaimStepBudget = 250 * time.Millisecond
)

func runLowPriorityReclaim(parent context.Context, initial int64) (int64, int64, string) {
	opts := autoIncrementalVacuumOptions()
	opts.MaxPages = min(int64(16384), opts.MaxPages)
	ctx, cancel := context.WithTimeout(parent, opts.MaxDuration)
	defer cancel()
	r, err := microReclaim(ctx, opts, true, incrementalVacuumResult{
		Mode: "incremental", InitialFree: initial, RemainingFree: initial,
	}, lowPriorityReclaimBatch)
	if r.ReclaimedPages > 0 && ctx.Err() == nil {
		passiveReclaimCheckpoint(ctx)
	}
	if err != nil && r.stop == "" {
		r.stop = reclaimStop(err)
	}
	return r.ReclaimedPages, r.RemainingFree, r.stop
}

func passiveReclaimCheckpoint(ctx context.Context) {
	ck, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if err := sqliteWALCheckpointPassive(ck); err != nil {
		log.Debugf("incremental reclaim passive checkpoint: %v", err)
	}
}

// Both automatic paths use the same committed microtransaction. The independent
// tick rechecks eligibility after each chunk; regular cleanup has already made
// its own (stricter) admission decision and may finish a small remainder.
func microReclaim(ctx context.Context, opts incrementalVacuumOptions, tick bool, r incrementalVacuumResult, batch func(context.Context, int64) (reclaimBatchStep, error)) (incrementalVacuumResult, error) {
	capPages := int64(reclaimMaxPages)
	if opts.ChunkPages > 0 {
		capPages = min(capPages, opts.ChunkPages)
	}
	n := min(int64(reclaimStartPages), capPages)
	var charged int64
	for misses := 0; r.RemainingFree > 0; {
		if err := ctx.Err(); err != nil {
			r.stop = reclaimStop(err)
			return r, err
		}
		if tick {
			if enabled, err := SettingGetBool(model.SettingKeyRelayLogReclaimEnabled); err != nil || !enabled {
				r.stop = "disabled"
				return r, nil
			}
		}
		request := min(n, r.RemainingFree)
		if opts.MaxPages > 0 {
			request = min(request, opts.MaxPages-charged)
		}
		start := time.Now()
		step, err := batch(ctx, request)
		elapsed := time.Since(start)
		switch {
		case err != nil && step.missed && misses < 3:
			// Only retry admission. Nothing was started; no lock, connection or
			// software gate is held across the wait. Never replay a failed commit.
			misses++
			n = min(int64(reclaimStartPages), capPages)
		case err != nil:
			r.stop = step.stop
			r.StoppedBusy = step.missed || isSQLiteBusyErr(err)
			return r, err
		default:
			misses = 0
			charged += request
			r.RemainingFree = step.free
			r.ReclaimedPages += step.moved
			if step.moved > 0 {
				r.Batches++
			}
			if step.stop != "" {
				r.stop = step.stop
				return r, nil
			}
			if opts.MaxPages > 0 && charged >= opts.MaxPages {
				r.stop, r.HitBudget = "budget", true
				return r, nil
			}
			switch {
			case elapsed < 8*time.Millisecond:
				n = min(capPages, 2*n)
			case elapsed > 20*time.Millisecond:
				n = max(int64(1), n/2)
			}
		}
		pause := opts.BatchPause
		if misses > 0 {
			pause = max(pause, 25*time.Millisecond)
		}
		if pause > 0 {
			timer := time.NewTimer(pause)
			select {
			case <-ctx.Done():
				timer.Stop()
				r.stop = reclaimStop(ctx.Err())
				return r, ctx.Err()
			case <-timer.C:
			}
		}
	}
	r.stop = "complete"
	return r, nil
}

type reclaimBatchStep struct {
	free, moved int64
	stop        string
	missed      bool // retryable contention strictly before BEGIN succeeded
}

func regularReclaimBatch(ctx context.Context, limit int64) (reclaimBatchStep, error) {
	return reclaimMicrobatch(ctx, limit, false)
}

func lowPriorityReclaimBatch(ctx context.Context, limit int64) (reclaimBatchStep, error) {
	return reclaimMicrobatch(ctx, limit, true)
}

func reclaimMicrobatch(parent context.Context, limit int64, tick bool) (step reclaimBatchStep, err error) {
	step.free = -1
	if limit <= 0 {
		step.stop = "budget"
		return step, nil
	}
	ctx, cancel := context.WithTimeout(parent, reclaimStepBudget)
	defer cancel()
	pool, err := db.GetDB().DB()
	if err != nil {
		step.stop = "pool_error"
		return step, err
	}
	stats := pool.Stats()
	if stats.MaxOpenConnections > 0 && stats.InUse >= stats.MaxOpenConnections {
		step.stop, step.missed = "pool_busy", true
		return step, ErrDBCompactBusy
	}
	acquire, done := context.WithTimeout(ctx, 25*time.Millisecond)
	conn, err := pool.Conn(acquire)
	done()
	if err != nil {
		step.stop = "pool_" + reclaimStop(err)
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			step.stop, step.missed = "pool_busy", true
			err = ErrDBCompactBusy
		}
		return step, err
	}
	defer conn.Close()
	release, ok := db.TrySQLiteMaintenanceWrite()
	if !ok {
		step.stop, step.missed = "foreground_gate", true
		return step, ErrDBCompactBusy
	}
	defer release()
	var original int
	step.stop = "connection_setup"
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&original); err != nil {
		return step, err
	}
	// Cancellation can arrive just after SQLite changed connection state.
	// Roll back with an independent context; discard if cleanup is uncertain.
	rollback := false
	defer func() {
		restore, done := context.WithTimeout(context.Background(), time.Second)
		defer done()
		if rollback {
			if _, e := conn.ExecContext(restore, "ROLLBACK"); e != nil {
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
				return
			}
		}
		if _, e := conn.ExecContext(restore, fmt.Sprintf("PRAGMA busy_timeout=%d", original)); e != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		return step, err
	}
	rollback = true
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		step.stop = "begin_" + reclaimStop(err)
		if isSQLiteBusyErr(err) {
			rollback, step.missed = false, true
		}
		return step, err
	}
	defer func() {
		if err != nil && (step.stop == "vacuum" || step.stop == "readback" || step.stop == "probe") {
			step.stop += "_" + reclaimStop(err)
		}
	}()
	step.stop = "probe"
	var mode, before, total int64
	if err := conn.QueryRowContext(ctx, "SELECT auto_vacuum, freelist_count, page_count FROM pragma_auto_vacuum, pragma_freelist_count, pragma_page_count").Scan(&mode, &before, &total); err != nil {
		return step, err
	}
	if mode != 2 || tick && !incrementalReclaimDue(before, total) {
		return reclaimBatchStep{free: before, stop: "ineligible"}, nil
	}
	if before == 0 {
		return reclaimBatchStep{free: 0, stop: "complete"}, nil
	}
	n := min(limit, before, int64(reclaimMaxPages))
	step.stop = "vacuum"
	rows, err := conn.QueryContext(ctx, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", n))
	if err != nil {
		return step, err
	}
	if err := drainIncrementalRows(rows); err != nil {
		return step, err
	}
	step.stop = "readback"
	var after, pages int64
	if err := conn.QueryRowContext(ctx, "SELECT freelist_count, page_count FROM pragma_freelist_count, pragma_page_count").Scan(&after, &pages); err != nil {
		return step, err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		step.stop = "commit_" + reclaimStop(err)
		return step, err
	}
	rollback = false
	// Pointer-map pages can make page_count fall by more than the free pages
	// retired. Credit only the common, committed decrease, never file bytes.
	step.free, step.moved = after, max(int64(0), min(n, before-after, total-pages))
	switch {
	case step.moved == 0:
		step.stop = "no_progress"
	case tick && !incrementalReclaimDue(after, pages):
		step.stop = "below_threshold"
	case after == 0:
		step.stop = "complete"
	default:
		step.stop = ""
	}
	return step, nil
}
