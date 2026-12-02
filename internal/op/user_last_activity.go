package op

import (
	"context"
	"fmt"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/utils/log"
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

	return db.GetDB().WithContext(ctx).Model(&model.User{}).
		Where("id = ? AND last_login_at <= ?", userID, loginAt).
		UpdateColumns(map[string]any{
			"last_login_ip": requestIP,
			"last_login_at": loginAt,
		}).Error
}

// UserRelayIPSaveDB 把待落库的 relay IP 审计批量写入数据库(每个用户只写最后一次)。
// 目前由周期任务 UserRelayIPSaveDBTask 驱动。
func UserRelayIPSaveDB(ctx context.Context) error {
	userRelayIPPendingLock.Lock()
	if len(userRelayIPPending) == 0 {
		userRelayIPPendingLock.Unlock()
		return nil
	}
	pending := userRelayIPPending
	userRelayIPPending = make(map[int]userRelayIPRecord, len(pending))
	userRelayIPPendingLock.Unlock()

	var firstErr error
	for userID, record := range pending {
		// 写失败不回队: 与中继日志 flush 的坏行丢弃同理, 免得一条写不进去的记录(如用户已删)
		// 让之后每轮都重试失败; 内存里的 userCache 仍然是最新值。
		if err := db.GetDB().WithContext(ctx).Model(&model.User{}).Where("id = ?", userID).Updates(map[string]any{
			"last_relay_ip": record.ip,
			"last_relay_at": record.relayAt,
		}).Error; err != nil && firstErr == nil {
			firstErr = fmt.Errorf("failed to record relay ip: %w", err)
		}
	}
	return firstErr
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
