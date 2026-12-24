package op

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 一次性流票据的核销契约。
//
// 【为什么要原子】旧的 Verify→Revoke 是两次独立临界区：两个并发消费者都能通过
// verify，同一张票能建两条 SSE；routing_trace 更是只 verify 从不 revoke。现在
// 「取出 + 判龄 + 删除」在同一把写锁内完成，性质是「恰好一个赢家」。

func TestRelayLogStreamTokenConsumeIsAtomic(t *testing.T) {
	token, err := RelayLogStreamTokenCreate(91, model.RelayLogScope{UserID: 7}, true)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	const consumers = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		winners []relayLogStreamTokenScope
	)
	start := make(chan struct{})
	for index := 0; index < consumers; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			scope, ok := RelayLogStreamTokenConsume(token, RelayLogStreamTokenMaxAge)
			if ok {
				mu.Lock()
				winners = append(winners, scope)
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("%d consumers redeemed the token, want exactly 1", len(winners))
	}
	if winners[0].ActorUserID != 91 || winners[0].UserID != 7 || !winners[0].IsAdmin {
		t.Fatalf("winner scope = %+v, want user 7 / admin", winners[0])
	}
	// 票已被核销：再消费一次必须失败，且 Verify（只读）也看不到它了。
	if _, ok := RelayLogStreamTokenConsume(token, RelayLogStreamTokenMaxAge); ok {
		t.Fatal("a consumed token was redeemed twice")
	}
	if _, ok := RelayLogStreamTokenVerify(token); ok {
		t.Fatal("a consumed token is still visible to Verify")
	}
}

func TestRelayLogStreamTokenConsumeRejectsExpired(t *testing.T) {
	token, err := RelayLogStreamTokenCreate(9, model.RelayLogScope{UserID: 9}, false)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	// 把票的签发时刻推回一分钟前（同包可直接改内部表）：等价于“页面放了一分钟才建连”。
	relayLogStreamTokensLock.Lock()
	stale := relayLogStreamTokens[token]
	stale.createdAt = time.Now().Add(-time.Minute)
	relayLogStreamTokens[token] = stale
	relayLogStreamTokensLock.Unlock()
	if _, ok := RelayLogStreamTokenConsume(token, RelayLogStreamTokenMaxAge); ok {
		t.Fatal("an expired token was accepted")
	}
	if _, ok := RelayLogStreamTokenVerify(token); ok {
		t.Fatal("an expired token must be destroyed on the failed consume")
	}

	// 正常票在有效期内仍然可用（对照，防止上面两条把规则写成“永远失败”）。
	fresh, err := RelayLogStreamTokenCreate(9, model.RelayLogScope{UserID: 9}, false)
	if err != nil {
		t.Fatalf("create fresh token: %v", err)
	}
	if _, ok := RelayLogStreamTokenConsume(fresh, RelayLogStreamTokenMaxAge); !ok {
		t.Fatal("a fresh token must be redeemable")
	}
}

func TestRelayLogStreamTokenMaxAgeIsUnder30s(t *testing.T) {
	if RelayLogStreamTokenMaxAge > 30*time.Second || RelayLogStreamTokenMaxAge <= 0 {
		t.Fatalf("max age = %v, want (0, 30s] so a leaked ticket cannot be replayed later", RelayLogStreamTokenMaxAge)
	}
}

// 实时流的权限复核必须读**权威行**：降级/停用要立刻可见，不能落在进程内旧缓存上。
func TestRelayLogStreamViewerStateReadsAuthoritativeRow(t *testing.T) {
	ctx := context.Background()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := UserInit(); err != nil {
		t.Fatalf("init user cache: %v", err)
	}
	admin, err := UserGet(1)
	if err != nil {
		t.Fatalf("load default admin: %v", err)
	}
	isAdmin, active, err := RelayLogStreamViewerState(ctx, admin.ID)
	if err != nil || !isAdmin || !active {
		t.Fatalf("viewer state = (%v, %v, %v), want an active admin", isAdmin, active, err)
	}

	// 直改库（模拟另一个副本/管理员改了角色）：缓存不变，但复核必须看到新值。
	if err := db.GetDB().Model(&model.User{}).Where("id = ?", admin.ID).
		Updates(map[string]any{"role": model.UserRoleUser, "status": model.UserStatusDisabled}).Error; err != nil {
		t.Fatalf("demote in db: %v", err)
	}
	isAdmin, active, err = RelayLogStreamViewerState(ctx, admin.ID)
	if err != nil {
		t.Fatalf("viewer state after demotion: %v", err)
	}
	if isAdmin || active {
		t.Fatalf("viewer state = (%v, %v) after demotion, want (false, false)", isAdmin, active)
	}
	if cached, err := UserGet(admin.ID); err == nil && (!cached.IsAdmin() || !cached.IsActive()) {
		t.Fatal("this test's premise is that the process cache is stale; it is not, so the DB read is not being proven")
	}
}
