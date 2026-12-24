package op

import (
	"context"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func RelayLogSweepOrphanBodyChunks(ctx context.Context, maxChunks int) (int, int64, error) {
	if !relayLogBodyTableReady(db.GetDB()) {
		return 0, 0, nil
	}
	if maxChunks <= 0 {
		maxChunks = 1000
	}
	for _, kind := range []string{bodyWorkRef, bodyWorkChunk} {
		if err := relayBodyPatrol(ctx, kind, min(maxChunks, relayBodyPatrolPage), false); err != nil {
			return 0, 0, err
		}
	}
	if _, _, err := relayBodyDrain(ctx, bodyWorkRef, maxChunks); err != nil {
		return 0, 0, err
	}
	return relayBodyDrain(ctx, bodyWorkChunk, maxChunks)
}

// Lock candidate rows before inspecting them. The final owner/ref predicate is
// authoritative inside the transaction; hints can be stale, shared or replayed.
// Do not use a read-pool snapshot to authorize removal.
func relayBodyDrain(ctx context.Context, kind string, limit int) (int, int64, error) {
	var deleted int
	var freed int64
	for checked := 0; checked < limit; {
		count := min(100, limit-checked)
		var seen, n int
		var b int64
		err := db.WriteTx(ctx, func(tx *gorm.DB) error {
			seen, n, b = 0, 0, 0
			if err := relayBodyGCReadCommitted(tx); err != nil {
				return err
			}
			keys, err := relayBodyWorkKeys(relayBodyLock(tx), kind, count)
			if err != nil || len(keys) == 0 {
				return err
			}
			seen = len(keys)
			if kind == bodyWorkRef {
				ids, err := relayBodyIDs(keys)
				if err != nil {
					return err
				}
				var refs []model.RelayLogBodyRef
				if err := relayBodyLock(tx).Select("id", "hash").Where("id IN ?", ids).
					Order("log_id, hash").Find(&refs).Error; err != nil {
					return err
				}
				// Reuse of an owner ID after discovery makes this a harmless
				// extra chunk hint; the ref itself is not removed.
				hashes := make([]string, len(refs))
				for i, r := range refs {
					hashes[i] = r.Hash
				}
				if err := relayBodyHint(tx, bodyWorkChunk, hashes); err != nil {
					return err
				}
				if err := tx.Where("id IN ?", ids).Where(bodyNoOwner).Delete(&model.RelayLogBodyRef{}).Error; err != nil {
					return err
				}
			} else {
				var locked []model.RelayLogBodyChunk
				if err := relayBodyLock(tx).Select("hash", "stored_size").Where("hash IN ?", keys).
					Order("hash").Find(&locked).Error; err != nil {
					return err
				}
				n, b, err = relayBodyDeleteLocked(tx, locked, bodyNoRef)
				if err != nil {
					return err
				}
			}
			return relayBodyAck(tx, kind, keys)
		})
		if err != nil {
			return deleted, freed, err
		}
		deleted += n
		freed += b
		checked += seen
		if seen < count {
			break
		}
	}
	return deleted, freed, nil
}
