package op

import (
	"errors"
	"fmt"
	"math"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrBatchKeyUnavailable signals a credential revoked after HTTP authentication.
var ErrBatchKeyUnavailable = errors.New("batch API key no longer available")

// Batch holds and earnings are two counters on the existing Key statistics
// row. ChargeReceipt / SettlementReceipt are the only write fences. Unlike
// the wallet, even an administrator-owned guest Key pays the quoted tariff.
func batchKeyAdmitTx(tx *gorm.DB, job *model.BatchImageJob) (*model.StatsAPIKey, error) {
	job.KeyReserved = nil
	if job.OwnerTokenID <= 0 || job.QuotedHold == 0 {
		return nil, nil
	}
	var key model.APIKey
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "user_id", "max_cost", "enabled", "expire_at", "revoked_at").
		First(&key, job.OwnerTokenID).Error; err != nil {
		return nil, err
	}
	// Recheck under the same lock as the new hold. Settlement must still
	// release existing reservations after the Key is disabled or expires.
	if key.UserID != job.OwnerUserID || !key.Enabled || key.IsRevoked() || (key.ExpireAt > 0 && key.ExpireAt < userQuotaNow().Unix()) {
		return nil, ErrBatchKeyUnavailable
	}
	job.KeyReserved = new(float64)
	if key.MaxCost <= 0 {
		return nil, nil
	}
	stats, err := batchKeyStatsTx(tx, key.ID)
	if err != nil {
		return nil, err
	}
	// Ordinary usage can be ahead of the periodic statistics flush. The
	// owner's admission lock spans the transaction and cache publication.
	apiKeyQuotaMu.Lock()
	cached := StatsAPIKeyGet(key.ID)
	if cached.InputCost+cached.OutputCost > stats.InputCost+stats.OutputCost {
		stats.StatsMetrics = cached.StatsMetrics
	}
	available := apiKeyAvailable(key, *stats)
	apiKeyQuotaMu.Unlock()
	if available <= userQuotaInflightEpsilon || job.QuotedHold > available+userQuotaInflightEpsilon {
		return nil, ErrAPIKeyMaxCost
	}
	*job.KeyReserved = job.QuotedHold
	stats.BatchReserved += job.QuotedHold
	return stats, writeBatchKeyStatsTx(tx, stats)
}

func batchKeySettleTx(tx *gorm.DB, job model.BatchImageJob, units int) (*model.StatsAPIKey, error) {
	if job.KeyReserved == nil || job.ChargeReceipt == nil || job.OwnerTokenID <= 0 {
		return nil, nil // no historical back-charge or synthetic Key
	}
	if !userQuotaValidCost(*job.KeyReserved) || !userQuotaValidCost(job.QuotedHold) || units < 0 {
		return nil, fmt.Errorf("invalid batch Key settlement")
	}
	// Deleting a Key must not prevent the owner's refund or resurrect stats.
	var key model.APIKey
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
		Where("id = ? AND user_id = ?", job.OwnerTokenID, job.OwnerUserID).Take(&key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stats, err := batchKeyStatsTx(tx, key.ID)
	if err != nil {
		return nil, err
	}
	stats.BatchReserved -= *job.KeyReserved
	if stats.BatchReserved < -userQuotaInflightEpsilon {
		return nil, fmt.Errorf("batch Key reservation missing")
	}
	if stats.BatchReserved <= userQuotaInflightEpsilon {
		stats.BatchReserved = 0
	}
	stats.BatchCost += math.Min(job.QuotedHold, job.UnitPriceSnapshot*float64(units))
	return stats, writeBatchKeyStatsTx(tx, stats)
}

func batchKeyStatsTx(tx *gorm.DB, id int) (*model.StatsAPIKey, error) {
	row := model.StatsAPIKey{APIKeyID: id}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return nil, err
	}
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "api_key_id = ?", id).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

func writeBatchKeyStatsTx(tx *gorm.DB, stats *model.StatsAPIKey) error {
	if !userQuotaValidCost(stats.BatchReserved) || !userQuotaValidCost(stats.BatchCost) {
		return fmt.Errorf("invalid batch Key totals")
	}
	// The ordinary model deliberately marks both columns read-only so that
	// StatsSaveDB cannot overwrite a later commit with an old snapshot.
	return tx.Table(tx.NamingStrategy.TableName("StatsAPIKey")).Where("api_key_id = ?", stats.APIKeyID).
		Updates(map[string]any{"batch_reserved": stats.BatchReserved, "batch_cost": stats.BatchCost}).Error
}

// Publish absolute counters only after a confirmed commit, retaining any
// synchronous updates that arrived while the wallet transaction was open.
func publishBatchKeyStats(stats *model.StatsAPIKey) {
	if stats == nil {
		return
	}
	statsAPIKeyCache.Update(stats.APIKeyID, func(current model.StatsAPIKey, exists bool) (model.StatsAPIKey, bool) {
		if !exists {
			return *stats, true
		}
		current.BatchReserved, current.BatchCost = stats.BatchReserved, stats.BatchCost
		return current, true
	})
}
