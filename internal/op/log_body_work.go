package op

import (
	"context"
	"slices"
	"strconv"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

const (
	bodyWorkRef         = "ref"
	bodyWorkChunk       = "chunk"
	bodyWorkLegacy      = "legacy"
	relayBodyPatrolPage = 256
	bodyNoOwner         = "NOT EXISTS (SELECT 1 FROM relay_logs WHERE relay_logs.id = relay_log_body_refs.log_id)"
	bodyNoRef           = "NOT EXISTS (SELECT 1 FROM relay_log_body_refs WHERE relay_log_body_refs.hash = relay_log_body_chunks.hash)"
)

func relayBodyHint(tx *gorm.DB, kind string, keys []string) error {
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if len(keys) == 0 {
		return nil
	}
	rows := make([]model.RelayLogBodyWork, len(keys))
	for i, key := range keys {
		rows[i] = model.RelayLogBodyWork{Kind: kind, WorkKey: key}
	}
	return tx.Clauses(relayBodyConflict(tx, "kind", "work_key")).CreateInBatches(&rows, 100).Error
}

func relayBodyWorkKeys(tx *gorm.DB, kind string, limit int) ([]string, error) {
	var keys []string
	err := tx.Model(&model.RelayLogBodyWork{}).Where("kind = ?", kind).
		Order("work_key").Limit(limit).Pluck("work_key", &keys).Error
	return keys, err
}

func relayBodyAck(tx *gorm.DB, kind string, keys []string) error {
	return tx.Where("kind = ? AND work_key IN ?", kind, keys).Delete(&model.RelayLogBodyWork{}).Error
}

func relayBodyIDs(keys []string) ([]int64, error) {
	ids := make([]int64, len(keys))
	for i, k := range keys {
		id, err := strconv.ParseInt(k, 10, 64)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	return ids, nil
}

func relayBodyIDKeys(ids []int64) []string {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = strconv.FormatInt(id, 10)
	}
	return keys
}

// Owner deletion records every detached hash before removing refs, in the same
// transaction. Keyset pages avoid materializing a giant owner's entire ref set.
func relayBodyMarkDetached(tx *gorm.DB, owners []int64) error {
	var after int64
	for {
		var refs []model.RelayLogBodyRef
		err := tx.Select("id", "hash").Where("log_id IN ? AND id > ?", owners, after).
			Order("id").Limit(relayBodyPatrolPage).Find(&refs).Error
		if err != nil || len(refs) == 0 {
			return err
		}
		keys := make([]string, len(refs))
		for i := range refs {
			keys[i] = refs[i].Hash
		}
		if err := relayBodyHint(tx, bodyWorkChunk, keys); err != nil {
			return err
		}
		after = refs[len(refs)-1].ID
		if len(refs) < relayBodyPatrolPage {
			return nil
		}
	}
}

// Scan at most limit PRIMARY KEYS, not LIMIT matching rows after an anti-join.
// Each cursor freezes its own high water mark so an active import cannot starve
// old ranges. Hints and cursor commit together; concurrent sweepers serialize
// on the per-kind row. Out-of-band changes below the cursor are seen next lap.
func relayBodyPatrol(ctx context.Context, kind string, limit int, octet bool) error {
	return db.WriteTx(ctx, func(tx *gorm.DB) error {
		c := model.RelayLogBodyCursor{Kind: kind}
		if err := tx.Clauses(relayBodyConflict(tx, "kind")).Create(&c).Error; err != nil {
			return err
		}
		if err := relayBodyLock(tx).Where("kind = ?", kind).Take(&c).Error; err != nil {
			return err
		}
		var keys []string
		if kind == bodyWorkChunk {
			base := tx.Model(&model.RelayLogBodyChunk{})
			if c.HighPK == "" {
				var high []string
				if err := base.Session(&gorm.Session{}).Order("hash DESC").Limit(1).Pluck("hash", &high).Error; err != nil || len(high) == 0 {
					return err
				}
				c.HighPK = high[0]
			}
			if err := base.Where("hash > ? AND hash <= ?", c.AfterPK, c.HighPK).
				Order("hash").Limit(limit).Pluck("hash", &keys).Error; err != nil {
				return err
			}
			if len(keys) > 0 {
				var orphan []string
				if err := tx.Model(&model.RelayLogBodyChunk{}).Where("hash IN ?", keys).Where(bodyNoRef).Pluck("hash", &orphan).Error; err != nil {
					return err
				}
				if err := relayBodyHint(tx, kind, orphan); err != nil {
					return err
				}
			}
		} else {
			entity := any(&model.RelayLogBodyRef{})
			if kind == bodyWorkLegacy {
				entity = &model.RelayLog{}
			}
			base := tx.Model(entity)
			if c.HighPK == "" {
				var high []int64
				if err := base.Session(&gorm.Session{}).Order("id DESC").Limit(1).Pluck("id", &high).Error; err != nil || len(high) == 0 {
					return err
				}
				c.HighPK = strconv.FormatInt(high[0], 10)
			}
			var after int64
			var err error
			if c.AfterPK != "" {
				after, err = strconv.ParseInt(c.AfterPK, 10, 64)
				if err != nil {
					return err
				}
			}
			high, err := strconv.ParseInt(c.HighPK, 10, 64)
			if err != nil {
				return err
			}
			var ids []int64
			if err := base.Where("id > ? AND id <= ?", after, high).Order("id").Limit(limit).Pluck("id", &ids).Error; err != nil {
				return err
			}
			keys = relayBodyIDKeys(ids)
			if len(ids) > 0 {
				var hits []int64
				q := tx.Model(entity).Where("id IN ?", ids).Where(bodyNoOwner)
				if kind == bodyWorkLegacy {
					q = relayBodyLegacyQuery(tx, ids, octet)
				}
				if err := q.Pluck("id", &hits).Error; err != nil {
					return err
				}
				if err := relayBodyHint(tx, kind, relayBodyIDKeys(hits)); err != nil {
					return err
				}
			}
		}
		if len(keys) < limit || keys[len(keys)-1] == c.HighPK {
			c.AfterPK, c.HighPK = "", ""
		} else {
			c.AfterPK = keys[len(keys)-1]
		}
		return tx.Model(&c).Select("after_pk", "high_pk").Updates(&c).Error
	})
}
