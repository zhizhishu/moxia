package op

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func relayLogBodyTableReady(conn *gorm.DB) bool {
	return conn != nil && conn.Migrator().HasTable(&model.RelayLogBodyChunk{}) && conn.Migrator().HasTable(&model.RelayLogBodyRef{})
}

// Hold conflicting rows until the owner and refs commit. PostgreSQL DO NOTHING
// alone would not hold that lock; UPDATE ... WHERE false locks without rewriting.
func relayBodyConflict(tx *gorm.DB, keys ...string) clause.OnConflict {
	c := clause.OnConflict{DoNothing: true}
	for _, k := range keys {
		c.Columns = append(c.Columns, clause.Column{Name: k})
	}
	if tx.Dialector.Name() == "postgres" {
		c.DoNothing = false
		c.DoUpdates = clause.AssignmentColumns(keys[:1])
		c.Where.Exprs = []clause.Expression{clause.Expr{SQL: "FALSE"}}
	}
	return c
}

func relayLogPersistBodyChunksTx(tx *gorm.DB, chunks []model.RelayLogBodyChunk, refs []model.RelayLogBodyRef) error {
	if len(chunks) == 0 && len(refs) == 0 {
		return nil
	}
	// A prepared sentinel must never commit without its payload. Actual writes
	// surface missing tables/permissions instead of treating a probe error as success.
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].Hash < chunks[j].Hash })
	if len(chunks) > 0 {
		if err := tx.Clauses(relayBodyConflict(tx, "hash")).CreateInBatches(&chunks, 100).Error; err != nil {
			return err
		}
	}
	if len(refs) == 0 {
		return nil
	}
	refs = slices.Clone(refs) // GORM may set IDs; retries must use logical keys.
	sort.Slice(refs, func(i, j int) bool {
		return refs[i].LogID < refs[j].LogID || refs[i].LogID == refs[j].LogID && refs[i].Hash < refs[j].Hash
	})
	for _, r := range refs {
		idx := sort.Search(len(chunks), func(i int) bool { return chunks[i].Hash >= r.Hash })
		if r.LogID <= 0 || idx == len(chunks) || chunks[idx].Hash != r.Hash {
			return fmt.Errorf("relay body: reference lacks locked payload")
		}
	}
	return tx.Omit("id").Clauses(relayBodyConflict(tx, "log_id", "hash")).CreateInBatches(&refs, 200).Error
}

func relayLogDeleteBodyRefsTx(tx *gorm.DB, logIDs []int64) error {
	if len(logIDs) == 0 || !relayLogBodyTableReady(tx) {
		return nil
	}
	for batch := range slices.Chunk(logIDs, 500) {
		if err := relayBodyMarkDetached(tx, batch); err != nil {
			return err
		}
		if err := tx.Where("log_id IN ?", batch).Delete(&model.RelayLogBodyRef{}).Error; err != nil {
			return err
		}
	}
	return nil
}

func relayLogStoredChunkBytes(ctx context.Context, conn *gorm.DB) (int64, error) {
	if !relayLogBodyTableReady(conn) {
		return 0, nil
	}
	var n int64
	err := conn.WithContext(ctx).Model(&model.RelayLogBodyChunk{}).Select("COALESCE(SUM(stored_size + 128), 0)").Scan(&n).Error
	return n, err
}

func relayBodyLock(tx *gorm.DB) *gorm.DB {
	if db.IsSQLite(tx) {
		return tx
	}
	return tx.Clauses(clause.Locking{Strength: "UPDATE"})
}

func relayBodyGCReadCommitted(tx *gorm.DB) error {
	if tx.Dialector.Name() == "postgres" {
		// A new statement snapshot after acquiring locks must see a writer's
		// committed refs even on installations defaulting to repeatable read.
		return tx.Exec("SET TRANSACTION ISOLATION LEVEL READ COMMITTED").Error
	}
	return nil
}

// Capacity eviction needs an exhaustive anti-join, not an empty sample page.
func relayBodySweepBeforeLiveEviction(ctx context.Context, maxChunks int) (deletedChunks int, freedBytes int64, err error) {
	if !relayLogBodyTableReady(db.GetDB()) {
		return
	}
	if maxChunks <= 0 {
		maxChunks = 1000
	}
	read := db.GetReadDB().WithContext(ctx)
	var ids []int64
	err = read.Model(&model.RelayLogBodyRef{}).Where(bodyNoOwner).Order("id").Limit(maxChunks).Pluck("id", &ids).Error
	if err != nil {
		return
	}
	for part := range slices.Chunk(ids, 200) {
		err = db.WriteTx(ctx, func(tx *gorm.DB) error {
			if e := relayBodyGCReadCommitted(tx); e != nil {
				return e
			}
			var locked []int64
			if e := relayBodyLock(tx).Model(&model.RelayLogBodyRef{}).Where("id IN ?", part).
				Order("log_id, hash").Pluck("id", &locked).Error; e != nil {
				return e
			}
			if len(locked) > 0 {
				if e := tx.Where("id IN ?", locked).Where(bodyNoOwner).Delete(&model.RelayLogBodyRef{}).Error; e != nil {
					return e
				}
			}
			// Direct sweeps already removed the candidate set; do not leave stale
			// work-queue hints for refs that are gone or verified live here.
			return relayBodyAck(tx, bodyWorkRef, relayBodyIDKeys(part))
		})
		if err != nil {
			return
		}
	}
	var candidates []string
	err = read.Model(&model.RelayLogBodyChunk{}).Where(bodyNoRef).Order("hash").Limit(maxChunks).Pluck("hash", &candidates).Error
	if err != nil {
		return
	}
	for part := range slices.Chunk(candidates, 100) {
		var n int
		var b int64
		err = db.WriteTx(ctx, func(tx *gorm.DB) error {
			n, b = 0, 0 // a busy transaction can be rolled back and replayed
			if e := relayBodyGCReadCommitted(tx); e != nil {
				return e
			}
			var locked []model.RelayLogBodyChunk
			if e := relayBodyLock(tx).Select("hash", "stored_size").Where("hash IN ?", part).
				Order("hash").Find(&locked).Error; e != nil {
				return e
			}
			var e error
			n, b, e = relayBodyDeleteLocked(tx, locked, bodyNoRef)
			if e != nil {
				return e
			}
			return relayBodyAck(tx, bodyWorkChunk, part)
		})
		if err != nil {
			return
		}
		deletedChunks += n
		freedBytes += b
	}
	// A capped ref scan can leave additional chunks pinned by stale refs.
	// Even if few chunks were freed, defer eviction until the backlog clears.
	if len(ids) == maxChunks {
		var left []int64
		err = read.Model(&model.RelayLogBodyRef{}).Where(bodyNoOwner).Limit(1).Pluck("id", &left).Error
		if err != nil || len(left) != 0 {
			if err == nil {
				err = fmt.Errorf("relay body: orphan refs remain; defer capacity eviction")
			}
			return
		}
	}
	if len(candidates) == maxChunks && deletedChunks < maxChunks {
		var left []string
		err = read.Model(&model.RelayLogBodyChunk{}).Where(bodyNoRef).Limit(1).Pluck("hash", &left).Error
		if err == nil && len(left) != 0 {
			err = fmt.Errorf("relay body: orphan chunks remain; defer capacity eviction")
		}
	}
	return
}

func RelayLogHydrateBodies(ctx context.Context, logs []model.RelayLog) error {
	return relayBodyHydrate(ctx, logs, false, true)
}

func RelayLogHydrateBodiesBestEffort(ctx context.Context, logs []model.RelayLog) {
	_ = relayBodyHydrate(ctx, logs, true, true)
}

func RelayLogHydrateBodyPtr(ctx context.Context, item *model.RelayLog) error {
	if item == nil || (!relayBodyCandidate(item.RequestContent) && !relayBodyCandidate(item.UpstreamRequestBody) && !relayBodyCandidate(item.ResponseContent)) {
		return nil
	}
	rows := []model.RelayLog{*item}
	if err := RelayLogHydrateBodies(ctx, rows); err != nil {
		return err
	}
	*item = rows[0]
	return nil
}

// This raw-string API verifies integrity, not ownership. Prefer the ID-bearing API.
func RelayLogDecodeBodyText(ctx context.Context, raw string) (string, error) {
	if !relayBodyCandidate(raw) {
		return raw, nil
	}
	rows := []model.RelayLog{{ResponseContent: raw}}
	err := relayBodyHydrate(ctx, rows, false, false)
	return rows[0].ResponseContent, err
}

func relayBodyHydrate(ctx context.Context, logs []model.RelayLog, bestEffort, checkOwner bool) error {
	type job struct {
		dst *string
		id  int64
		m   relayBodyManifest
	}
	var jobs []job
	var hashes []string
	var ids []int64
	for i := range logs {
		for _, f := range relayBodyFields(&logs[i]) {
			if !relayBodyCandidate(*f) {
				continue
			}
			m, err := relayBodyParse(*f)
			if err != nil {
				if bestEffort {
					continue
				}
				return err
			}
			jobs = append(jobs, job{f, logs[i].ID, m})
			ids = append(ids, logs[i].ID)
		}
	}
	if len(jobs) == 0 {
		return nil
	}
	if db.GetReadDB() == nil {
		return fmt.Errorf("relay body: no database")
	}
	conn := db.GetReadDB().WithContext(ctx)
	type pair struct {
		id   int64
		hash string
	}
	owned := make(map[pair]bool)
	if checkOwner {
		slices.Sort(ids)
		for part := range slices.Chunk(slices.Compact(ids), 500) {
			var refs []model.RelayLogBodyRef
			if err := conn.Select("log_id", "hash").Where("log_id IN ?", part).Find(&refs).Error; err != nil {
				if bestEffort {
					continue
				}
				return err
			}
			for _, r := range refs {
				owned[pair{r.LogID, r.Hash}] = true
			}
		}
	}
	allowed := jobs[:0]
	for _, j := range jobs {
		if checkOwner && (j.id <= 0 || slices.ContainsFunc(j.m.Chunks, func(h string) bool { return !owned[pair{j.id, h}] })) {
			if bestEffort {
				continue
			}
			return fmt.Errorf("relay body: missing reference for log %d", j.id)
		}
		allowed = append(allowed, j)
		hashes = append(hashes, j.m.Chunks...)
	}
	slices.Sort(hashes)
	pieces := make(map[string][]byte)
	for part := range slices.Chunk(slices.Compact(hashes), 500) {
		var chunks []model.RelayLogBodyChunk
		if err := conn.Select("hash", "encoding", "raw_size", "data").Where("hash IN ?", part).Find(&chunks).Error; err != nil {
			if bestEffort {
				continue
			}
			return err
		}
		for _, c := range chunks {
			data, err := relayBodyDecodeChunk(c)
			if err != nil {
				if bestEffort {
					continue
				}
				return err
			}
			pieces[c.Hash] = data
		}
	}
	for _, j := range allowed {
		value, err := relayBodyAssemble(j.m, pieces)
		if err != nil {
			if bestEffort {
				continue
			}
			return err
		}
		*j.dst = value
	}
	return nil
}
