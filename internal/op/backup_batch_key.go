package op

import (
	"errors"
	"math"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Spent totals cannot be reconstructed from the surviving jobs: users may
// delete settled batches. Do not attach a deleted Key's totals to another ID.
func exportBatchKeyBalances(tx *gorm.DB, dump *model.DBDump, w *model.WalletBackup) error {
	var rows []model.StatsAPIKey
	if err := tx.Select("api_key_id", "batch_reserved", "batch_cost").
		Where("batch_reserved <> 0 OR batch_cost <> 0").Order("api_key_id").Find(&rows).Error; err != nil {
		return err
	}
	keys := make(map[int]bool, len(dump.APIKeys))
	for _, key := range dump.APIKeys {
		keys[key.ID] = true
	}
	for _, row := range rows {
		if keys[row.APIKeyID] {
			w.BatchKeys = append(w.BatchKeys, model.BackupBatchKey{APIKeyID: row.APIKeyID, Reserved: row.BatchReserved, Cost: row.BatchCost})
		}
	}
	return nil
}

func restoreBatchKeyBalances(tx *gorm.DB, dump *model.DBDump) error {
	bad := errors.New("batch Key totals conflict with recovery snapshot")
	keys := make(map[int]model.APIKey, len(dump.APIKeys))
	for _, key := range dump.APIKeys {
		keys[key.ID] = key
	}
	holds := map[int]float64{}
	for _, job := range dump.Wallet.Jobs {
		if job.KeyReserved == nil {
			continue // legacy jobs are not retroactively charged
		}
		amount := *job.KeyReserved
		if job.ChargeReceipt == nil || job.OwnerTokenID <= 0 || !userQuotaValidCost(amount) || (amount != 0 && amount != job.QuotedHold) {
			return bad
		}
		if key, ok := keys[job.OwnerTokenID]; ok {
			if key.UserID != job.OwnerUserID {
				return bad
			}
			if job.SettlementReceipt == nil && amount > 0 {
				holds[key.ID] += amount
			}
		}
	}
	seen := map[int]bool{}
	for _, row := range dump.Wallet.BatchKeys {
		id := row.APIKeyID
		src, ok := keys[id]
		if id <= 0 || !ok || seen[id] || !userQuotaValidCost(row.Cost) || !userQuotaValidCost(row.Reserved) ||
			math.Abs(row.Reserved-holds[id]) > userQuotaInflightEpsilon {
			return bad
		}
		seen[id] = true
		delete(holds, id)
		var dst model.APIKey
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&dst, id).Error; err != nil ||
			dst.UserID != src.UserID || dst.APIKey != src.APIKey {
			return bad
		}
		var existing model.StatsAPIKey
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&existing, "api_key_id = ?", id).Error
		if err == nil {
			// Repeat imports are idempotent; never roll live spending back.
			if existing.BatchReserved != row.Reserved || existing.BatchCost != row.Cost {
				return bad
			}
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		// Ordinary stats snapshots cannot write the receipt-owned columns.
		if err := tx.Table(tx.NamingStrategy.TableName("StatsAPIKey")).Create(map[string]any{
			"api_key_id": id, "batch_reserved": row.Reserved, "batch_cost": row.Cost,
		}).Error; err != nil {
			return err
		}
	}
	if len(holds) != 0 {
		return bad
	}
	return nil
}
