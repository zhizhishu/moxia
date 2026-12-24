package db

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
)

var sqliteWriteSem = make(chan struct{}, 1)

func IsSQLite(conn *gorm.DB) bool {
	return conn != nil && conn.Dialector != nil && conn.Dialector.Name() == "sqlite"
}

func IsBusyError(err error) bool {
	if err == nil {
		return false
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		switch coded.Code() & 0xff {
		case 5, 6:
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "sqlite_locked") ||
		strings.Contains(msg, "database is locked") || strings.Contains(msg, "database table is locked")
}

func RetryOnBusy(ctx context.Context, maxAttempts int, fn func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	delays := [...]time.Duration{8, 20, 50, 120, 250}
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn()
		if !IsBusyError(err) || attempt >= maxAttempts {
			return err
		}
		i := attempt - 1
		if i >= len(delays) {
			i = len(delays) - 1
		}
		delay := delays[i] * time.Millisecond
		if i < len(delays)-1 {
			delay += time.Duration(time.Now().UnixNano() % int64(3*time.Millisecond))
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func acquireSQLiteWrite(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case sqliteWriteSem <- struct{}{}:
		return func() { <-sqliteWriteSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TrySQLiteMaintenanceWrite takes one idle writer slot without joining the
// queue. A foreground sender already waiting on sqliteWriteSem gets the next
// slot on release. Callers must release after one bounded microtransaction.
func TrySQLiteMaintenanceWrite() (release func(), ok bool) {
	select {
	case sqliteWriteSem <- struct{}{}:
		return func() { <-sqliteWriteSem }, true
	default:
		return nil, false
	}
}

type sqliteWriteHeldKey struct{}

type writeScope struct {
	base   *gorm.DB
	conn   *gorm.DB
	active atomic.Bool
}

// WriteExec runs replay-safe work. Use WriteTx when several statements must commit
// together. For synchronous nested calls, pass conn.Statement.Context (or a child
// of it), not the original request context. Do not use that scope in a goroutine.
func WriteExec(ctx context.Context, fn func(conn *gorm.DB) error) error {
	return runWrite(ctx, false, fn)
}

// WriteTx retries the entire SQLite transaction on BUSY/LOCKED. Return any inner
// error; only the outermost transaction is retried, not a statement in a snapshot.
// Synchronous nested WriteTx uses a savepoint on tx.Statement.Context's connection.
func WriteTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return runWrite(ctx, true, fn)
}

func runWrite(ctx context.Context, transaction bool, fn func(*gorm.DB) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	base := GetDB()
	if base == nil {
		return errors.New("database not initialized")
	}
	run := func(conn *gorm.DB) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		call := func(inner *gorm.DB) error {
			scope := &writeScope{base: base, conn: inner}
			scope.active.Store(true)
			defer scope.active.Store(false)
			return fn(inner.WithContext(context.WithValue(ctx, sqliteWriteHeldKey{}, scope)))
		}
		conn = conn.WithContext(ctx)
		if transaction {
			return conn.Transaction(call)
		}
		return call(conn)
	}
	if held, ok := ctx.Value(sqliteWriteHeldKey{}).(*writeScope); ok {
		if held.base != base || !held.active.Load() {
			return errors.New("database write callback has finished")
		}
		return run(held.conn)
	}
	if !IsSQLite(base) {
		return run(base)
	}
	release, err := acquireSQLiteWrite(ctx)
	if err != nil {
		return err
	}
	defer release()
	return RetryOnBusy(ctx, 5, func() error { return run(base) })
}
