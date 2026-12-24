package op

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

var relayLogSubscribers = make(map[chan model.RelayLog]struct{})

var relayLogSubscribersLock sync.RWMutex

type relayLogStreamTokenScope struct {
	model.RelayLogScope
	ActorUserID  int // authenticated issuer, never taken from a query filter
	IsAdmin      bool
	StartTime    int
	EndTime      int
	HasTimeRange bool
	createdAt    time.Time
}

var relayLogStreamTokens = make(map[string]relayLogStreamTokenScope)

var relayLogStreamTokensLock sync.RWMutex

func RelayLogStreamTokenCreate(actorUserID int, scope model.RelayLogScope, isAdmin bool) (string, error) {
	return RelayLogStreamTokenCreateWithTimeRange(actorUserID, scope, isAdmin, nil, nil)
}

func RelayLogStreamTokenCreateWithTimeRange(actorUserID int, scope model.RelayLogScope, isAdmin bool, startTime, endTime *int) (string, error) {
	if actorUserID <= 0 {
		return "", fmt.Errorf("missing stream actor")
	}
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	token := hex.EncodeToString(bytes)
	if scope.UpstreamModelMismatch != nil {
		value := *scope.UpstreamModelMismatch
		scope.UpstreamModelMismatch = &value
	}
	tokenScope := relayLogStreamTokenScope{
		RelayLogScope: scope, ActorUserID: actorUserID, IsAdmin: isAdmin, createdAt: time.Now(),
	}
	if startTime != nil && endTime != nil {
		tokenScope.StartTime = *startTime
		tokenScope.EndTime = *endTime
		tokenScope.HasTimeRange = true
	}

	relayLogStreamTokensLock.Lock()
	relayLogStreamTokens[token] = tokenScope
	relayLogStreamTokensLock.Unlock()

	return token, nil
}

// MetadataFilter explicitly lists predicates that live state and route records
// can evaluate. Any unrepresented (including newly added) filter fails closed.
func (s relayLogStreamTokenScope) MetadataFilter() (model.RelayLogScope, bool) {
	f := model.RelayLogScope{
		UserID: s.UserID, APIKeyID: s.APIKeyID, Endpoint: s.Endpoint, Model: s.Model,
		Provider: s.Provider, HideModelTest: s.HideModelTest,
	}
	issued := s.RelayLogScope
	issued.Redact, issued.UserProjection = false, false // set by the current viewer, not request filters
	return f, !s.HasTimeRange && f == issued && f.UserID >= 0 && f.APIKeyID >= 0
}

// RelayLogStreamTokenVerify 只读查看票，不核销、不判龄。
//
// Deprecated: 仅供测试/诊断；建立 SSE 连接一律用 RelayLogStreamTokenConsume，
// 否则又回到「先验证再核销」的非原子老路。
func RelayLogStreamTokenVerify(token string) (relayLogStreamTokenScope, bool) {
	relayLogStreamTokensLock.RLock()
	scope, ok := relayLogStreamTokens[token]
	relayLogStreamTokensLock.RUnlock()
	return scope, ok
}

// RelayLogStreamTokenMaxAge 是一次性票的寿命上限。
//
// 票的唯一用途是「拿到它之后立刻建立一条 SSE 连接」（签票→建连实际是毫秒级）。
// 30 秒足够跨一次页面跳转与一次连接重试，又短到即使票被写进日志/历史也不足以被重放。
const RelayLogStreamTokenMaxAge = 30 * time.Second

// RelayLogStreamTokenConsume 在**同一把写锁**内完成「取出 + 年龄校验 + 删除核销」。
//
// 【为什么必须原子】旧的 Verify→Revoke 是两次独立临界区：两个并发消费者都能通过
// verify，同一张票能建两条流；routing_trace 更是只 verify 从不 revoke，票可无限复用。
// 这里先 delete 再判龄：票一律当场销毁（过期票也不例外），但只有「存在且未过期」
// 的那一次返回 true——恰好一个赢家。
func RelayLogStreamTokenConsume(token string, maxAge time.Duration) (relayLogStreamTokenScope, bool) {
	if token == "" {
		return relayLogStreamTokenScope{}, false
	}
	relayLogStreamTokensLock.Lock()
	defer relayLogStreamTokensLock.Unlock()
	scope, ok := relayLogStreamTokens[token]
	if !ok {
		return relayLogStreamTokenScope{}, false
	}
	delete(relayLogStreamTokens, token)
	if maxAge > 0 && time.Since(scope.createdAt) > maxAge {
		return relayLogStreamTokenScope{}, false
	}
	return scope, true
}

// RelayLogStreamViewerState 读一次用户的**权威**角色与启用状态（直读主库，绕过内存缓存）。
//
// 【为什么不读 userCache】缓存只在本进程的写路径上刷新：多副本部署时别的实例把
// 管理员降级/停用，本进程的缓存不会变。实时连接一开可能几小时，撤权必须落到权威行。
// 【成本】一条主键查询；SSE 与导出在每次交付前重新核权。SQLite 的独立读池连接
// 同一个主库文件（不是副本），避免这些查询挤占写池或在新写连接初始化时与写操作争锁。
// 每次核权都是独立查询，不复用导出页的旧事务快照。
func RelayLogStreamViewerState(ctx context.Context, userID int) (isAdmin bool, active bool, err error) {
	read := db.GetReadDB()
	if userID <= 0 || read == nil {
		return false, false, fmt.Errorf("invalid user id: %d", userID)
	}
	var row struct {
		Role   model.UserRole
		Status model.UserStatus
	}
	if err := read.WithContext(ctx).Model(&model.User{}).
		Select("role", "status").Where("id = ?", userID).Take(&row).Error; err != nil {
		return false, false, err
	}
	return row.Role == model.UserRoleAdmin, row.Status == model.UserStatusActive, nil
}

// RelayLogStreamTokenRevoke 删掉一张票（幂等）。
//
// 新代码用 Consume（取出即核销）；保留这个出口是为了让“验证”与“销毁”分离的
// 测试替身仍能工作，也作为任何未消费实现的第二道保险。
func RelayLogStreamTokenRevoke(token string) {
	relayLogStreamTokensLock.Lock()
	delete(relayLogStreamTokens, token)
	relayLogStreamTokensLock.Unlock()
}

// RelayLogStreamTokenSweep drops stream tokens minted more than olderThan ago and returns
// how many were removed. Tokens are single-use (revoked on consume), but one created and
// never consumed — the admin opened the log page then closed it before the SSE connected —
// otherwise lingers forever. A minted token is meant to be redeemed within seconds, so a
// generous sweep age reclaims only genuinely-dead tokens.
func RelayLogStreamTokenSweep(olderThan time.Duration) int {
	if olderThan <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-olderThan)
	relayLogStreamTokensLock.Lock()
	removed := 0
	for token, scope := range relayLogStreamTokens {
		if scope.createdAt.Before(cutoff) {
			delete(relayLogStreamTokens, token)
			removed++
		}
	}
	relayLogStreamTokensLock.Unlock()
	return removed
}

func RelayLogSubscribe() chan model.RelayLog {
	ch := make(chan model.RelayLog, 10)
	relayLogSubscribersLock.Lock()
	relayLogSubscribers[ch] = struct{}{}
	relayLogSubscribersLock.Unlock()
	return ch
}

func RelayLogUnsubscribe(ch chan model.RelayLog) {
	relayLogSubscribersLock.Lock()
	delete(relayLogSubscribers, ch)
	relayLogSubscribersLock.Unlock()
	close(ch)
}

func notifySubscribers(relayLog model.RelayLog) {
	relayLogSubscribersLock.RLock()
	defer relayLogSubscribersLock.RUnlock()

	for ch := range relayLogSubscribers {
		select {
		case ch <- relayLog:
		default:
		}
	}
}
