package op

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// statsBreakdownSem 限制同时跑的聚合查询：仪表盘一屏会发好几个，别让它们一起压在 SQLite 上。
var statsBreakdownSem = make(chan struct{}, 2)

// Cache only immutable persisted aggregates, never names resolved from the user/key
// tables or the mutable pending queue. The public report is rebuilt for each caller.
const statsCacheTTL = 30 * time.Second
const statsCacheCapacity = 64

type statsScope struct {
	kind   string // breakdown dimension, user-trend, or usage
	actor  int
	role   model.UserRole
	filter UsageReportFilter
}

type statsCacheKey struct {
	statsScope
	db         *gorm.DB
	start, end int64
	zone       string
	maxID      int64
	epoch      uint64
	// rollupSeq 是读快照时的折叠序号：汇总表一变键就变，等同于刷新 epoch。
	rollupSeq uint64
}

type statsSnapshot struct {
	rows   []statsAggRow
	oldest int64 // retained history for the report actor (not the requested date filter)
}

type statsEntry struct {
	statsSnapshot
	expires time.Time
}

type statsFlight struct {
	done   chan struct{}
	result statsSnapshot
	err    error
}

type statsCache struct {
	sync.Mutex
	entries map[statsCacheKey]statsEntry
	flights map[statsCacheKey]*statsFlight
}

var persistedStats = statsCache{entries: make(map[statsCacheKey]statsEntry), flights: make(map[statsCacheKey]*statsFlight)}

func (c *statsCache) get(ctx context.Context, key statsCacheKey, load func() (statsSnapshot, error)) (statsSnapshot, error) {
	for {
		if err := ctx.Err(); err != nil {
			return statsSnapshot{}, err
		}
		c.Lock()
		if e, ok := c.entries[key]; ok && time.Now().Before(e.expires) {
			c.Unlock()
			return e.statsSnapshot, nil
		}
		if f := c.flights[key]; f != nil {
			c.Unlock()
			select {
			case <-ctx.Done():
				return statsSnapshot{}, ctx.Err()
			case <-f.done:
				if err := ctx.Err(); err != nil {
					return statsSnapshot{}, err
				}
				// A disconnected leader does not cancel independent callers.
				if errors.Is(f.err, context.Canceled) || errors.Is(f.err, context.DeadlineExceeded) {
					continue
				}
				return f.result, f.err
			}
		}
		f := &statsFlight{done: make(chan struct{})}
		c.flights[key] = f
		c.Unlock()
		f.result, f.err = load()
		if err := ctx.Err(); err != nil {
			f.err = err
		}
		c.Lock()
		if f.err == nil {
			if len(c.entries) >= statsCacheCapacity {
				var oldest statsCacheKey
				var expires time.Time
				for k, e := range c.entries {
					if expires.IsZero() || e.expires.Before(expires) {
						oldest, expires = k, e.expires
					}
				}
				delete(c.entries, oldest)
			}
			c.entries[key] = statsEntry{f.result, time.Now().Add(statsCacheTTL)}
		}
		delete(c.flights, key)
		close(f.done)
		c.Unlock()
		return f.result, f.err
	}
}
