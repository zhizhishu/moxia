package op

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
)

// UserRecordRelayIP 记录用户最近一次中继的 IP 与时间。只更新内存缓存 + 挂进待落库表,
// DB 由 UserRelayIPSaveDBTask 周期批量补齐(转发路径上不再每请求同步 UPDATE users)。
// ctx 保留是为了调用方签名不变。
func UserRecordRelayIP(userID int, requestIP string, relayAt int64, ctx context.Context) error {
	requestIP = normalizeRequestIP(requestIP)
	if userID <= 0 || requestIP == "" {
		return nil
	}
	if relayAt <= 0 {
		relayAt = time.Now().Unix()
	}
	// Same per-user lock as UserRecordUsage: read the latest cached user and write back only
	// the relay-IP fields under it, so this can never overwrite a concurrent balance
	// deduction with a pre-deduction snapshot of the struct.
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	user, err := UserGet(userID)
	if err != nil {
		return err
	}
	if relayAt < user.LastRelayAt {
		return nil
	}
	user.LastRelayIP = requestIP
	user.LastRelayAt = relayAt
	userCache.Set(user.ID, user)

	userRelayIPPendingLock.Lock()
	userRelayIPPending[user.ID] = userRelayIPRecord{ip: requestIP, relayAt: relayAt}
	userRelayIPPendingLock.Unlock()
	return nil
}

// UserRecordWebLogin 记一次**成功**的网页登录：最近可信 IP + 时间。
//
// 与 UserRecordRelayIP 的区别：登录不是热路径（一个用户一次登录一条），所以直接落库，
// 不进周期批量表。落库用单条「按时间单调」的条件更新（last_login_at <= 本次时间才写）：
// 两个并发登录、或一个慢的旧登录在新登录之后才写进去，都不会把新的地址/时间盖成旧的。
// 写失败只记诊断、不影响登录本身（调用方处理错误）。
func UserRecordWebLogin(userID int, requestIP string, loginAt int64, ctx context.Context) error {
	requestIP = normalizeRequestIP(requestIP)
	if userID <= 0 || requestIP == "" {
		return nil
	}
	if loginAt <= 0 {
		loginAt = time.Now().Unix()
	}
	// 缓存里也只写「不倒退」的那一份：同一个 per-user 锁下读最新的缓存用户，只改这两个
	// 字段写回，既不会用过时快照盖掉并发扣费，也不会让缓存比 DB 更新。
	mu := lockUser(userID)
	mu.Lock()
	if user, err := UserGet(userID); err == nil && loginAt >= user.LastLoginAt {
		user.LastLoginIP = requestIP
		user.LastLoginAt = loginAt
		userCache.Set(user.ID, user)
	}
	mu.Unlock()

	return db.WriteExec(ctx, func(conn *gorm.DB) error {
		return conn.Model(&model.User{}).Where("id = ? AND last_login_at <= ?", userID, loginAt).
			UpdateColumns(map[string]any{"last_login_ip": requestIP, "last_login_at": loginAt}).Error
	})
}

var userRelayIPFlushMu sync.Mutex

// UserRelayIPSaveDB 把待落库的 relay IP 审计批量写入数据库(每个用户只写最后一次)。
// 目前由周期任务 UserRelayIPSaveDBTask 驱动。
func UserRelayIPSaveDB(ctx context.Context) error {
	userRelayIPFlushMu.Lock()
	defer userRelayIPFlushMu.Unlock()
	userRelayIPPendingLock.Lock()
	if len(userRelayIPPending) == 0 {
		userRelayIPPendingLock.Unlock()
		return nil
	}
	pending := userRelayIPPending
	userRelayIPPending = make(map[int]userRelayIPRecord, len(pending))
	userRelayIPPendingLock.Unlock()

	return flushLastActivity(ctx, pending, &userRelayIPPendingLock, &userRelayIPPending, &model.User{}, "last_relay_ip", "last_relay_at")
}

// UserRelayIPSaveDBTask 是周期任务入口(签名对齐 StatsSaveDBTask)。
func UserRelayIPSaveDBTask() {
	ctx, cancel := context.WithTimeout(context.Background(), userRelayIPSaveTimeout)
	defer cancel()
	if err := UserRelayIPSaveDB(ctx); err != nil {
		log.Warnf("user relay ip save db error: %v", err)
	}
	// Key 的「最近使用」同一类审计字段，跟着同一个周期任务落库。
	apiKeyLastUsedSaveDBTask()
}

// Last-use snapshots contain no additive deltas. The timestamp guard makes a
// retry idempotent even if the database lost the acknowledgement after commit.
func flushLastActivity(ctx context.Context, pending map[int]userRelayIPRecord, mu *sync.Mutex, live *map[int]userRelayIPRecord, entity any, ipCol, timeCol string) error {
	var firstErr error
	for id, rec := range pending {
		err := db.WriteExec(ctx, func(conn *gorm.DB) error {
			return conn.Model(entity).Where("id = ? AND ("+timeCol+" IS NULL OR "+timeCol+" <= ?)", id, rec.relayAt).
				UpdateColumns(map[string]any{ipCol: rec.ip, timeCol: rec.relayAt}).Error
		})
		if err != nil {
			mu.Lock()
			if newer, ok := (*live)[id]; !ok || rec.relayAt > newer.relayAt {
				(*live)[id] = rec
			}
			mu.Unlock()
			if firstErr == nil {
				firstErr = fmt.Errorf("save %s: %w", timeCol, err)
			}
		}
	}
	return firstErr
}

// Keep counts in the bounded pending map until a row is acknowledged; ingress
// can still merge a newer sample. Serialize callers so a snapshot is never spent
// twice. A returned statement error rolled back; failed non-BUSY COMMIT after
// all statements succeeded is ambiguous, so report it without replaying.
func flushCountedAudit[T any](ctx context.Context, mu *sync.Mutex, live *map[string]*T, count func(*T) *int64, save func(*gorm.DB, T) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	type sample struct {
		owner *T
		value T
	}
	mu.Lock()
	batch := make(map[string]sample, len(*live))
	for k, p := range *live {
		batch[k] = sample{p, *p}
	}
	mu.Unlock()
	var firstErr error
	for k, item := range batch {
		if err := ctx.Err(); err != nil {
			if firstErr != nil {
				return firstErr
			}
			return err // all untouched snapshots are still pending
		}
		// Observe the transaction's result inside the write gate. Cancellation
		// during the outer BUSY backoff is still a confirmed non-commit.
		ambiguous := false
		err := db.WriteExec(ctx, func(conn *gorm.DB) error {
			atCommit := false
			txErr := conn.Transaction(func(tx *gorm.DB) error {
				if err := save(tx, item.value); err != nil {
					return err
				}
				atCommit = true
				return nil
			})
			ambiguous = atCommit && txErr != nil && !db.IsBusyError(txErr)
			return txErr
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if err != nil && !ambiguous {
			continue // not committed: the snapshot and any newer records are still pending
		}
		if ambiguous {
			log.Warnf("audit counter commit unconfirmed; not replaying %d request(s)", *count(&item.value))
		}
		mu.Lock()
		if current := (*live)[k]; current == item.owner {
			left := count(current)
			*left -= *count(&item.value)
			if *left == 0 {
				delete(*live, k)
			}
		}
		mu.Unlock()
	}
	return firstErr
}
