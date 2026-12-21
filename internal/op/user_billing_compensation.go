package op

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
)

// Memory only: shutdown tries to drain; process loss is not a durable receipt.
type userBillingDelta struct {
	debit, ceiling, monthly, floor float64
	resetAt, oldReset              int64
	reset, review                  bool
}

type userBillingAccount struct {
	store *gorm.DB
	id    int
}

type userQuotaPendingItem struct {
	account   userBillingAccount
	sourceKey string
	cost      float64
	failed    int64
	outcome   string
}

type userQuotaPendingKey struct {
	account userBillingAccount
	source  string
}

var (
	userBillingMu           sync.RWMutex
	userBillingPending      = make(map[userBillingAccount]userBillingDelta)
	userQuotaPendingSettles = make(map[userQuotaPendingKey]userQuotaPendingItem)
)

func userBillingPendingFor(id int) userBillingDelta {
	userBillingMu.RLock()
	defer userBillingMu.RUnlock()
	return userBillingPending[userBillingAccount{db.GetDB(), id}]
}

func userBillingSetPending(id int, p userBillingDelta) {
	userBillingMu.Lock()
	defer userBillingMu.Unlock()
	k := userBillingAccount{db.GetDB(), id}
	if p == (userBillingDelta{}) {
		delete(userBillingPending, k)
	} else {
		userBillingPending[k] = p
	}
}

func userBillingReviewError(id int) error {
	if userBillingPendingFor(id).review {
		return fmt.Errorf("user %d has an indeterminate billing commit; reconciliation required", id)
	}
	return nil
}

// Other money paths can publish a fresh DB row (e.g. a top-up). Do not spend
// funds already promised to a pending debit. Fresh credit becomes available on
// reconciliation, never by discarding the pending charge.
func userBillingLimitCached(u model.User) model.User {
	p := userBillingPendingFor(u.ID)
	if p.debit > 0 && u.Balance > p.ceiling {
		u.Balance = p.ceiling
	}
	if p.monthly > 0 && u.MonthlyResetAt == p.resetAt && u.MonthlyUsed < p.floor {
		u.MonthlyUsed = p.floor
	}
	return u
}

// Called with every user shard locked from SELECT through ReplaceAll.
func userOverlayPendingBilling(byID map[int]model.User) {
	userBillingMu.Lock()
	defer userBillingMu.Unlock()
	for k, p := range userBillingPending {
		u, ok := byID[k.id]
		if !ok || k.store != db.GetDB() {
			continue
		}
		if p.debit > 0 {
			if p.review {
				u.Balance = min(u.Balance, p.ceiling)
			} else {
				u.Balance = maxFloat(u.Balance-p.debit, 0)
			}
			p.ceiling = u.Balance
		}
		if p.reset && u.MonthlyResetAt != p.resetAt && (u.MonthlyResetAt == p.oldReset || u.MonthlyResetAt < p.resetAt) {
			u.MonthlyResetAt, u.MonthlyUsed = p.resetAt, 0
		}
		if p.monthly > 0 && u.MonthlyResetAt == p.resetAt {
			if p.review {
				u.MonthlyUsed = max(u.MonthlyUsed, p.floor)
			} else {
				u.MonthlyUsed += p.monthly
			}
			p.floor = u.MonthlyUsed
		}
		byID[k.id], userBillingPending[k] = u, p
	}
}

func userBillingReadMoney(tx *gorm.DB, id int, u *model.User) error {
	return tx.Select("id", "balance", "monthly_used", "monthly_reset_at", "monthly_limit", "monthly_expire_at").
		Where("id = ?", id).Take(u).Error
}

// Caller owns lockUser. UPDATE and reread belong to ONE transaction: a busy
// reread rolls back the mutation before WriteExec re-enters the callback.
func userBillingPersistLocked(ctx context.Context, id int, p userBillingDelta) error {
	if p.review {
		return userBillingReviewError(id)
	}
	var fresh model.User
	var indeterminate bool
	err := db.WriteExec(ctx, func(conn *gorm.DB) error {
		bodyFinished := false
		err := conn.Transaction(func(tx *gorm.DB) error {
			row := func() *gorm.DB { return tx.Model(&model.User{}).Where("id = ?", id) }
			if p.debit > 0 {
				debit := gorm.Expr("CASE WHEN balance >= ? THEN balance - ? ELSE 0 END", p.debit, p.debit)
				if err := row().Update("balance", debit).Error; err != nil {
					return err
				}
			}
			if p.reset {
				// Separate statements also avoid MySQL's left-to-right SET evaluation.
				if err := row().Where("monthly_reset_at <> ? AND (monthly_reset_at = ? OR monthly_reset_at < ?)",
					p.resetAt, p.oldReset, p.resetAt).Updates(map[string]any{
					"monthly_used": 0, "monthly_reset_at": p.resetAt,
				}).Error; err != nil {
					return err
				}
			}
			if p.monthly > 0 {
				if err := row().Where("monthly_reset_at = ?", p.resetAt).
					Update("monthly_used", gorm.Expr("monthly_used + ?", p.monthly)).Error; err != nil {
					return err
				}
			}
			if err := userBillingReadMoney(tx, id, &fresh); err != nil {
				return err
			}
			bodyFinished = true
			return nil
		})
		// An unacknowledged COMMIT is not evidence of rollback. A real SQLite
		// BUSY/LOCKED on COMMIT is retryable; other commit errors need review.
		indeterminate = err != nil && bodyFinished && !(db.IsSQLite(conn) && db.IsBusyError(err))
		return err
	})
	if err != nil {
		if indeterminate {
			p.review = true
			userBillingSetPending(id, p)
		}
		return err
	}
	fresh.Balance = roundBalance(fresh.Balance)
	userCacheMergeMoney(fresh)
	userBillingSetPending(id, userBillingDelta{})
	return nil
}

func userQuotaEnqueueSettlementRetry(sourceKey string, userID int, targetCost float64, failedUnits int64, outcome string) {
	userBillingMu.Lock()
	defer userBillingMu.Unlock()
	account := userBillingAccount{db.GetDB(), userID}
	key := userQuotaPendingKey{account, sourceKey}
	if _, found := userQuotaPendingSettles[key]; found {
		return
	}
	if len(userQuotaPendingSettles) >= 4096 {
		log.Errorf("billing settlement retry queue full; reconcile open receipt for user %d", userID)
		return
	}
	userQuotaPendingSettles[key] = userQuotaPendingItem{account, sourceKey, targetCost, failedUnits, outcome}
}

func UserBillingPendingCount() int {
	userBillingMu.RLock()
	defer userBillingMu.RUnlock()
	return len(userBillingPending) + len(userQuotaPendingSettles)
}

func UserBillingFlushPending(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	store := db.GetDB()
	userBillingMu.RLock()
	var ids []int
	var settles []userQuotaPendingItem
	for k := range userBillingPending {
		if k.store == store {
			ids = append(ids, k.id)
		}
	}
	for _, item := range userQuotaPendingSettles {
		if item.account.store == store {
			settles = append(settles, item)
		}
	}
	userBillingMu.RUnlock()

	var failures error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, err)
		}
		mu := lockUser(id)
		mu.Lock()
		if p := userBillingPendingFor(id); p != (userBillingDelta{}) {
			if err := userBillingPersistLocked(ctx, id, p); err != nil {
				failures = errors.Join(failures, fmt.Errorf("flush user %d: %w", id, err))
			}
		}
		mu.Unlock()
	}
	for _, item := range settles {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, err)
		}
		_, err := UserQuotaSettle(ctx, item.sourceKey, item.account.id, item.cost, item.failed, item.outcome, nil)
		if err != nil {
			// A different terminal result must not be replayed forever or overwritten.
			var receipt model.UserQuotaReceipt
			check := store.WithContext(ctx).Select("settled_at").Where("source_key = ? AND user_id = ?", item.sourceKey, item.account.id).Take(&receipt).Error
			if !errors.Is(check, gorm.ErrRecordNotFound) && (check != nil || receipt.SettledAt <= 0) {
				failures = errors.Join(failures, err)
				continue
			}
			log.Warnf("dropping terminal billing settlement retry for user %d: %v", item.account.id, err)
		}
		userBillingMu.Lock()
		delete(userQuotaPendingSettles, userQuotaPendingKey{item.account, item.sourceKey})
		userBillingMu.Unlock()
	}
	return failures
}

func UserBillingFlushTask() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := UserBillingFlushPending(ctx); err != nil {
		log.Warnf("user billing flush: %v", err)
	}
}
