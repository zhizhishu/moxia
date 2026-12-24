package op

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// The full paged scan remains the oracle, including for filtered/user scopes and
// non-SQLite engines. Only the global, both-table total uses SQLite's ledger.
func relayLogMeasureForCache(ctx context.Context, conn *gorm.DB, scope *model.RelayLogScope, includeIndex bool) (relayLogStorageMeasurement, error) {
	if db.IsSQLite(conn) && includeIndex && (scope == nil || *scope == (model.RelayLogScope{})) {
		m, err := relayLogMeasureMeter(ctx, conn)
		if !errors.Is(err, errMeterUnavailable) {
			return m, err
		}
	}
	return relayLogMeasureStorage(ctx, conn, scope, includeIndex)
}

var errMeterUnavailable = errors.New("capacity ledger schema unavailable")

const meterBatch = 128

func relayLogQuotaMeasurement(ctx context.Context) (relayLogStorageMeasurement, error) {
	reader := db.GetReadDB()
	if db.IsSQLite(reader) {
		// Do not base a destruction decision on the UI's one-minute TTL.
		return relayLogMeasureForCache(ctx, reader, nil, true)
	}
	return relayLogStorageMeasured(ctx, nil)
}

// The watermark and both queues are checked in ONE SQLite snapshot. No prefix,
// partial rebuild or cached dirty value is usable as a quota measurement.
const meterReady = "phase=3 AND NOT EXISTS (SELECT 1 FROM mx_meter_dirty) AND NOT EXISTS (SELECT 1 FROM mx_meter_cdirty)"

const meterSchema = "SELECT COUNT(*) FROM sqlite_master WHERE (type='table' AND name IN ('relay_log_body_refs','mx_meter_state','mx_meter_rows','mx_meter_chunks','mx_meter_dirty','mx_meter_cdirty')) OR (type='trigger' AND name GLOB 'mx_meter_v1_[012]_[iud]')"

func meterSnapshot(conn *gorm.DB) (relayLogStorageMeasurement, bool, error) {
	var m relayLogStorageMeasurement
	row := conn.Raw("SELECT main_bytes,index_bytes,chunk_bytes,orphan_bytes,rows_n,COALESCE((SELECT MAX(id) FROM relay_logs),0),serial,token,(" + meterReady + "),(" + meterSchema + ") FROM mx_meter_state WHERE id=1").Row()
	var ready bool
	var objects int
	err := row.Scan(&m.MainBytes, &m.IndexBytes, &m.ChunkBytes, &m.OrphanBytes, &m.Rows, &m.Upper, &m.MeterSerial, &m.MeterToken, &ready, &objects)
	if err == nil && (objects != 15 || m.MeterSerial <= 0 || m.MeterToken == "" || m.Rows < 0 || m.MainBytes < 0 || m.ChunkBytes < 0 || m.OrphanBytes < 0 || m.IndexBytes < m.OrphanBytes) {
		err = errMeterUnavailable
	}
	return m, ready, err
}

func relayLogMeasureMeter(ctx context.Context, reader *gorm.DB) (relayLogStorageMeasurement, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	epoch, err := relayLogStorageEpoch()
	if err != nil {
		return relayLogStorageMeasurement{}, err
	}
	page, release, err := relayLogStorageScanContext(ctx)
	if err != nil {
		return relayLogStorageMeasurement{}, err
	}
	var schemaCount int
	err = reader.WithContext(page).Raw(meterSchema).Row().Scan(&schemaCount)
	var m relayLogStorageMeasurement
	var ready, fast bool
	if err == nil && schemaCount != 15 {
		err = errMeterUnavailable
	}
	if err == nil {
		m, ready, err = meterSnapshot(reader.WithContext(page))
	}
	if err == nil && !ready {
		fast, err = relayLogHasOctetLength(page, reader)
	}
	release()
	for !ready && err == nil {
		if ctx.Err() != nil {
			return relayLogStorageMeasurement{}, ctx.Err()
		}
		// Each commit retains BOTH the replay cursor and the new totals. Give
		// foreground writers their gate back after at most one bounded batch.
		err = db.WriteTx(ctx, func(tx *gorm.DB) error {
			if db.GetReadDB() != reader {
				return errLogStorageChanged
			}
			if err := meterReconcileBatch(tx, fast); err != nil {
				return err
			}
			var e error
			m, ready, e = meterSnapshot(tx)
			return e
		})
	}
	if err != nil {
		return relayLogStorageMeasurement{}, err
	}
	if now, err := relayLogStorageEpoch(); err != nil || now != epoch {
		return relayLogStorageMeasurement{}, errLogStorageChanged
	}
	m.Generation = epoch
	return m, nil
}

// This check runs INSIDE the transaction that deletes the measured prefix.
// If another connection has written even at an old ID (or has reconciled the
// dirty keys), never let a stale total authorize deletion.
func meterCheckForDelete(tx *gorm.DB, m relayLogStorageMeasurement) error {
	if m.MeterSerial == 0 {
		return nil // paged exact path
	}
	var ok int
	if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM mx_meter_state WHERE id=1 AND serial=? AND token=? AND "+meterReady+" AND ("+meterSchema+")=15)", m.MeterSerial, m.MeterToken).Row().Scan(&ok); err != nil {
		return err
	}
	if ok != 1 {
		return errLogStorageChanged
	}
	return nil
}

func meterReconcileBatch(tx *gorm.DB, fast bool) error {
	// Acquire the SQLite write reservation BEFORE selecting a batch. Busy retry
	// restarts the complete transaction; no mutation is acknowledged twice.
	claim := tx.Exec("UPDATE mx_meter_state SET phase=phase WHERE id=1 AND NOT (" + meterReady + ")")
	if claim.Error != nil || claim.RowsAffected == 0 {
		return claim.Error // another reader may already have finished this batch
	}
	if err := meterAdvanceBootstrap(tx); err != nil {
		return err
	}
	var ids []int64
	if err := tx.Table("mx_meter_dirty").Order("id").Limit(meterBatch).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if len(ids) > 0 {
		if err := meterReconcileIDs(tx, ids, fast); err != nil {
			return err
		}
	}
	var hashes []string
	if err := tx.Table("mx_meter_cdirty").Order("hash").Limit(meterBatch).Pluck("hash", &hashes).Error; err != nil {
		return err
	}
	if len(hashes) > 0 {
		if err := meterReconcileChunks(tx, hashes); err != nil {
			return err
		}
	}
	return tx.Exec("UPDATE mx_meter_state SET serial=serial+1 WHERE id=1").Error
}

func meterAdvanceBootstrap(tx *gorm.DB) error {
	var phase int
	if err := tx.Raw("SELECT phase FROM mx_meter_state WHERE id=1").Row().Scan(&phase); err != nil {
		return err
	}
	if phase == 3 {
		return nil
	}
	if phase < 0 || phase > 2 {
		return errMeterUnavailable
	}
	source := []string{"relay_logs", "relay_log_search", "relay_log_body_chunks"}[phase]
	queue, key, cursor := "mx_meter_dirty", "id", "id_cursor"
	if phase == 2 {
		queue, key, cursor = "mx_meter_cdirty", "hash", "hash_cursor"
	}
	// Use a scalar cursor parameter (not a join/OR) so a late hash page still
	// seeks directly into the primary key instead of rescanning prior keys.
	ceiling := []string{"main_end", "index_end", "hash_end"}[phase]
	bound := key + " <= (SELECT " + ceiling + " FROM mx_meter_state WHERE id=1)"
	window := "SELECT " + key + " FROM " + source + " WHERE " + bound + " AND " + key + " > (SELECT " + cursor + " FROM mx_meter_state WHERE id=1) ORDER BY " + key + " LIMIT ?"
	if phase == 2 {
		var first bool
		if err := tx.Raw("SELECT hash_cursor IS NULL FROM mx_meter_state WHERE id=1").Row().Scan(&first); err != nil {
			return err
		}
		if first {
			window = "SELECT hash FROM relay_log_body_chunks WHERE " + bound + " ORDER BY hash LIMIT ?"
		}
	}
	if err := tx.Exec("INSERT OR IGNORE INTO "+queue+"("+key+") "+window, meterBatch).Error; err != nil {
		return err
	}
	// The page is unchanged inside this transaction. No OFFSET and no global
	// bootstrap INSERT/scan, including on upgrade of a large pre-existing DB.
	var next any
	if err := tx.Raw("SELECT MAX("+key+") FROM ("+window+") AS new_keys", meterBatch).Row().Scan(&next); err != nil {
		return err
	}
	if next == nil {
		return tx.Exec("UPDATE mx_meter_state SET phase=phase+1,id_cursor=0 WHERE id=1").Error
	}
	if raw, ok := next.([]byte); ok {
		next = string(raw)
	}
	return tx.Exec("UPDATE mx_meter_state SET "+cursor+"=? WHERE id=1", next).Error
}

func meterReconcileIDs(tx *gorm.DB, ids []int64, fast bool) error {
	const fields = "main_bytes,index_bytes,orphan_bytes,rows_n"
	const sums = "COALESCE(SUM(main_bytes),0),COALESCE(SUM(index_bytes),0),COALESCE(SUM(orphan_bytes),0),COALESCE(SUM(rows_n),0)"
	var a, b, c, n int64
	if err := tx.Raw("SELECT "+sums+" FROM mx_meter_rows WHERE id IN ?", ids).Row().Scan(&a, &b, &c, &n); err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM mx_meter_rows WHERE id IN ?", ids).Error; err != nil {
		return err
	}
	// Use exactly the paged oracle's database byte expressions, not Go struct
	// sizes. NULL main is an orphan if its projection exists. Negative/zero
	// IDs are excluded just as the old paged scan starts at id > 0.
	main, index := relayLogMainBytesExpr("l.", fast)+"+256", relayLogIndexBytesExpr("s.", fast)
	insert := "INSERT INTO mx_meter_rows(id," + fields + ") SELECT k.id,CASE WHEN l.id IS NULL THEN 0 ELSE " + main + " END,CASE WHEN s.id IS NULL THEN 0 ELSE " + index + " END,CASE WHEN l.id IS NULL THEN " + index + " ELSE 0 END,CASE WHEN l.id IS NULL THEN 0 ELSE 1 END FROM mx_meter_dirty k LEFT JOIN relay_logs l ON l.id=k.id LEFT JOIN relay_log_search s ON s.id=k.id WHERE k.id IN ? AND k.id>0 AND (l.id IS NOT NULL OR s.id IS NOT NULL)"
	if err := tx.Exec(insert, ids).Error; err != nil {
		return err
	}
	var x, y, z, count int64
	if err := tx.Raw("SELECT "+sums+" FROM mx_meter_rows WHERE id IN ?", ids).Row().Scan(&x, &y, &z, &count); err != nil {
		return err
	}
	if err := tx.Exec("UPDATE mx_meter_state SET main_bytes=main_bytes+?,index_bytes=index_bytes+?,orphan_bytes=orphan_bytes+?,rows_n=rows_n+? WHERE id=1", x-a, y-b, z-c, count-n).Error; err != nil {
		return err
	}
	return tx.Exec("DELETE FROM mx_meter_dirty WHERE id IN ?", ids).Error
}

func meterReconcileChunks(tx *gorm.DB, hashes []string) error {
	const sum = "SELECT COALESCE(SUM(chunk_bytes),0) FROM mx_meter_chunks WHERE hash IN ?"
	var before, after int64
	if err := tx.Raw(sum, hashes).Row().Scan(&before); err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM mx_meter_chunks WHERE hash IN ?", hashes).Error; err != nil {
		return err
	}
	if err := tx.Exec("INSERT INTO mx_meter_chunks(hash,chunk_bytes) SELECT hash,stored_size+128 FROM relay_log_body_chunks WHERE hash IN ?", hashes).Error; err != nil {
		return err
	}
	if err := tx.Raw(sum, hashes).Row().Scan(&after); err != nil {
		return err
	}
	if err := tx.Exec("UPDATE mx_meter_state SET chunk_bytes=chunk_bytes+? WHERE id=1", after-before).Error; err != nil {
		return err
	}
	return tx.Exec("DELETE FROM mx_meter_cdirty WHERE hash IN ?", hashes).Error
}
