package op

import (
	"context"
	"errors"
	"slices"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

const cacheDiagnosticPageSize = 64

func walkCacheDiagnosticLogs(ctx context.Context, visit func(model.RelayLog)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	read := db.GetReadDB()
	if read == nil {
		return errors.New("cache diagnostics: no database")
	}

	// Snapshot before the first read: a concurrent flush must not move a row
	// between our DB scan and our view of the pending queue. Only pending IDs
	// need tracking, not an ID set proportional to the history.
	relayLogCacheLock.Lock()
	cached := relayLogCache.snapshot()
	relayLogCacheLock.Unlock()
	pending := make(map[int64]struct{}, len(cached))
	for i := range cached {
		pending[cached[i].ID] = struct{}{}
	}

	// Diagnostics cover all retained times. The primary key alone is a unique
	// cursor even for tied or out-of-order timestamps. Walk backwards so new
	// higher IDs cannot extend the scan, without assuming a minimum ID.
	var before int64
	for page := 0; ; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		query := read.WithContext(ctx).Model(&model.RelayLog{}).
			Select("id", "time", "user_id", "api_key_id", "request_endpoint", "request_path",
				"request_model_name", "actual_model_name", "input_tokens", "cache_hit_tokens",
				"cache_write_tokens", "cache_input_tokens", "request_content", "error_code", "error_strategy").
			Order("id DESC").Limit(cacheDiagnosticPageSize)
		if page > 0 {
			query = query.Where("id < ?", before)
		}
		var rows []model.RelayLog
		if err := query.Find(&rows).Error; err != nil {
			return err
		}
		n := len(rows)
		if n == 0 {
			break
		}
		// Advance and resolve DB precedence before filtering: even an entirely
		// excluded page can have older history and matching cache entries.
		before = rows[n-1].ID
		for i := range rows {
			delete(pending, rows[i].ID)
		}
		rows = slices.DeleteFunc(rows, relayLogClientEmptyRequest)
		if err := RelayLogHydrateBodies(ctx, rows); err != nil {
			return err
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			visit(row)
		}
		if n < cacheDiagnosticPageSize {
			break
		}
	}

	for _, row := range cached {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Like relayLogDedupe, keep the first pending copy of a nonzero ID.
		if row.ID != 0 {
			if _, ok := pending[row.ID]; !ok {
				continue
			}
			delete(pending, row.ID)
		}
		if !relayLogClientEmptyRequest(row) {
			visit(row)
		}
	}
	return ctx.Err()
}
