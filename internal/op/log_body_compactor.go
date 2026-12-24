package op

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

var relayBodyColumns = [3]string{"request_content", "upstream_request_body", "response_content"}

const relayBodyProjection = "id, request_content, upstream_request_body, response_content"

func relayBodyLegacyQuery(read *gorm.DB, ids []int64, octet bool) *gorm.DB {
	return relayBodyLegacyFilter(read, octet).Where("id IN ?", ids)
}

func relayBodyLegacyFilter(read *gorm.DB, octet bool) *gorm.DB {
	var terms []string
	var args []any
	for _, col := range relayBodyColumns {
		// Do not use LIKE: all the underscores in the marker would be wildcards.
		prefix := "SUBSTR(" + col + ", 1, ?)"
		if read.Dialector.Name() == "mysql" {
			prefix = "CAST(" + prefix + " AS BINARY)" // exact even in a case-insensitive collation
		}
		terms = append(terms, "("+relayLogColumnBytesSQL(col, octet)+" >= ? AND "+prefix+" <> ?)")
		args = append(args, RelayLogBodyChunkThreshold, len(RelayLogBodySentinelPrefix), RelayLogBodySentinelPrefix)
	}
	return read.Model(&model.RelayLog{}).Where("("+strings.Join(terms, " OR ")+")", args...)
}

// All compression happens before opening the transaction. The second read under
// a write lock compares the actual three strings (not collation-dependent SQL
// equality). A concurrent replacement/deletion is skipped, never resurrected.
func relayBodyCompactBatch(ctx context.Context, old, next []model.RelayLog, chunks []model.RelayLogBodyChunk, refs []model.RelayLogBodyRef) (int, int64, error) {
	ids := make([]int64, len(old))
	for i := range old {
		ids[i] = old[i].ID
	}
	var n int
	var delta int64
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		n, delta = 0, 0
		var live []model.RelayLog
		if err := relayBodyLock(tx).Select(relayBodyProjection).Where("id IN ?", ids).
			Order("id").Find(&live).Error; err != nil {
			return err
		}
		current := make(map[int64]model.RelayLog, len(live))
		for _, row := range live {
			current[row.ID] = row
		}
		accepted := make(map[int64]bool)
		for i, row := range old {
			now, ok := current[row.ID]
			if !ok || row.RequestContent != now.RequestContent || row.UpstreamRequestBody != now.UpstreamRequestBody || row.ResponseContent != now.ResponseContent {
				continue
			}
			from, to := relayBodyFields(&row), relayBodyFields(&next[i])
			updates := make(map[string]any, len(from))
			var reduction int64
			for k, col := range relayBodyColumns {
				if *from[k] != *to[k] {
					updates[col] = *to[k]
					reduction += int64(len(*from[k]) - len(*to[k]))
				}
			}
			if len(updates) == 0 {
				continue
			}
			q := tx.Model(&model.RelayLog{}).Where("id = ?", row.ID).UpdateColumns(updates)
			if q.Error != nil {
				return q.Error
			}
			if q.RowsAffected == 1 {
				accepted[row.ID] = true
				n++
				delta += reduction
			}
		}
		needed := make(map[string]bool)
		var links []model.RelayLogBodyRef
		for _, r := range refs {
			if accepted[r.LogID] {
				needed[r.Hash] = true
				links = append(links, r)
			}
		}
		var payloads []model.RelayLogBodyChunk
		for _, c := range chunks {
			if needed[c.Hash] {
				payloads = append(payloads, c)
				// Conservative logical-byte estimate: charge even reused chunks.
				delta -= int64(c.StoredSize) + 128
			}
		}
		return relayLogPersistBodyChunksTx(tx, payloads, links)
	})
	if err != nil {
		return 0, 0, err
	}
	return n, delta, nil
}

// The caller holds all candidate chunk locks. Recheck references in a separate
// statement after acquiring them, then delete the exact same subset in one SQL
// statement. Any count discrepancy rolls back instead of estimating bytes.
func relayBodyDeleteLocked(tx *gorm.DB, locked []model.RelayLogBodyChunk, noRef string) (int, int64, error) {
	if len(locked) == 0 {
		return 0, 0, nil
	}
	keys := make([]string, 0, len(locked))
	for _, c := range locked {
		keys = append(keys, c.Hash)
	}
	var free []model.RelayLogBodyChunk
	if err := tx.Select("hash", "stored_size").Where("hash IN ?", keys).Where(noRef).Find(&free).Error; err != nil || len(free) == 0 {
		return 0, 0, err
	}
	keys = keys[:0]
	var bytes int64
	for _, c := range free {
		keys = append(keys, c.Hash)
		bytes += int64(c.StoredSize) + 128
	}
	q := tx.Where("hash IN ?", keys).Where(noRef).Delete(&model.RelayLogBodyChunk{})
	if q.Error != nil {
		return 0, 0, q.Error
	}
	if q.RowsAffected != int64(len(keys)) {
		return 0, 0, fmt.Errorf("relay body: orphan set changed during sweep")
	}
	return len(keys), bytes, nil
}

func RelayLogCompactLegacyBodies(ctx context.Context, maxRows int, maxDuration time.Duration) (compactedRows int, savedBytes int64, err error) {
	if !relayLogBodyTableReady(db.GetDB()) {
		return
	}
	if maxRows <= 0 {
		maxRows = 128
	}
	if maxDuration <= 0 {
		maxDuration = 20 * time.Second
	}
	work, cancel := context.WithTimeout(ctx, maxDuration)
	defer cancel()
	defer func() {
		// Exhausting our own budget is normal; caller cancellation is not.
		if work.Err() == context.DeadlineExceeded && ctx.Err() == nil && err == context.DeadlineExceeded {
			err = nil
		}
		savedBytes = max(savedBytes, 0)
	}()
	read := db.GetReadDB()
	octet, err := relayLogHasOctetLength(work, read)
	if err != nil {
		return
	}
	if err = relayBodyPatrol(work, bodyWorkLegacy, relayBodyPatrolPage, octet); err != nil {
		return
	}
	first := true
	for examined := 0; examined < maxRows; {
		keys, e := relayBodyWorkKeys(read.WithContext(work), bodyWorkLegacy, min(8, maxRows-examined))
		if e != nil || len(keys) == 0 {
			return compactedRows, savedBytes, e
		}
		ids, e := relayBodyIDs(keys)
		if e != nil {
			return compactedRows, savedBytes, e
		}
		var batch []model.RelayLog
		e = relayBodyLegacyQuery(read.WithContext(work), ids, octet).Select(relayBodyProjection).Order("id").Find(&batch).Error
		if e != nil {
			return compactedRows, savedBytes, e
		}
		if !first {
			timer := time.NewTimer(15 * time.Millisecond)
			select {
			case <-work.Done():
				timer.Stop()
				return compactedRows, savedBytes, work.Err()
			case <-timer.C:
			}
		}
		first = false
		next, chunks, refs := relayLogPrepareBatchBodies(batch, time.Now().Unix())
		if !relayLogStorageMutationMu.TryLock() {
			return compactedRows, savedBytes, nil
		}
		e = func() error {
			defer relayLogStorageMutationMu.Unlock()
			n, delta, writeErr := relayBodyCompactBatch(work, batch, next, chunks, refs)
			if n > 0 {
				compactedRows += n
				savedBytes += delta
				relayLogStorageCache.Lock()
				relayLogStorageCache.generation++
				clear(relayLogStorageCache.entries)
				relayLogStorageCache.Unlock()
			}
			return writeErr
		}()
		if e != nil {
			return compactedRows, savedBytes, e
		}
		// Ack only after commit. A crash between commit and ack just rechecks
		// the now-inline/sentinel predicate instead of rewriting the row twice.
		if e = db.WriteTx(work, func(tx *gorm.DB) error {
			return relayBodyAck(tx, bodyWorkLegacy, keys)
		}); e != nil {
			return compactedRows, savedBytes, e
		}
		examined += len(keys)
	}
	return
}
