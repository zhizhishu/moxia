package op

import (
	"context"
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
)

// UserCanRelay 是中继请求唯一的一道额度闸，现在是「检查 + 预留」的原子步骤。
//
// 返回的 reservation 必须由调用方在请求结束时交给 UserReleaseQuota 归还
// （中间件用 defer 保证，见 middleware/auth.go）。返回 0 表示没有预留
// （管理员或被拒绝时不占用）。
//
// 与旧版的区别：旧版只返回 error，不做任何记账，N 个并发请求能同时通过检查。
// 现在在 lockUser 内一次性完成"读最新余额 → 扣掉在途预留算 available → 判定 → 记账"，
// 同一用户的并发准入被串行化，超额从 N 倍收敛到 1 个请求的量级。
func UserCanRelay(userID int, ctx context.Context) (float64, error) {
	user, err := UserGet(userID)
	if err != nil {
		return 0, err
	}
	if !user.IsActive() {
		return 0, fmt.Errorf("user is disabled")
	}
	if user.IsAdmin() {
		return 0, nil
	}

	// 锁内重新读：锁外那次 UserGet 只为快速失败（禁用/不存在），
	// 真正的判定必须基于锁内最新值，否则读到的余额可能是上一次扣费之前的快照。
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()

	user, err = UserGet(userID)
	if err != nil {
		return 0, err
	}
	if !user.IsActive() {
		return 0, fmt.Errorf("user is disabled")
	}
	if user.IsAdmin() {
		return 0, nil
	}
	if err := userBillingReviewError(user.ID); err != nil {
		return 0, err
	}
	user, err = UserRefreshMonthlyWindow(user.ID, ctx)
	if err != nil {
		return 0, err
	}

	inflight := userQuotaInflightOf(user.ID)
	if userMonthlyActive(user) {
		available := user.MonthlyLimit - user.MonthlyUsed - inflight
		if available <= 0 {
			return 0, fmt.Errorf("monthly quota has been used up")
		}
		reservation := userQuotaReserveOf(available)
		setUserQuotaInflight(user.ID, inflight+reservation)
		return reservation, nil
	}
	available := user.Balance - inflight
	if available <= 0 {
		return 0, fmt.Errorf("user quota has been used up")
	}
	reservation := userQuotaReserveOf(available)
	setUserQuotaInflight(user.ID, inflight+reservation)
	return reservation, nil
}

// UserReleaseQuota 归还在 UserCanRelay 里占用的在途预留。
//
// 必须与 UserCanRelay 成对调用（中间件 defer）。实际扣费由 UserRecordUsage 在请求
// 完成时独立完成，这里只负责把"在途"这个临时占用清掉 —— 两者的顺序是
// "先扣实际费用，再退预留"，所以释放后 available 回到真实余额。
//
// 容错：reservation <= 0 或没有记录时是 no-op；累加结果用 maxFloat 夹到 0，
// 避免任何异常配对把用户的在途占用变成负数（那会凭空放大可用额度）。
func UserReleaseQuota(userID int, reservation float64) {
	if userID <= 0 || reservation <= 0 {
		return
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	userQuotaInflightMu.Lock()
	defer userQuotaInflightMu.Unlock()
	remaining := maxFloat(userQuotaInflight[userID]-reservation, 0)
	// 浮点累加残渣：1000 次 0.01 的加减会留下 ~1e-16 的尾巴（实测 1.353e-16）。
	// 不清掉的话，健康用户在高并发之后会永久残留一个微小的"在途"额度占用，
	// 虽然量级无害，但会让 available 永远差一点点，且这种残渣会随用户数累积。
	// 用与 float64 精度相当的 epsilon 归零。
	if remaining <= userQuotaInflightEpsilon {
		delete(userQuotaInflight, userID)
		return
	}
	userQuotaInflight[userID] = remaining
}

// UserHasBalance 报告该用户是否有足够余额/月卡额度承担 amount。
//
// 【为什么单独一个函数，而不是复用 UserCanRelay】
// UserCanRelay 是**鉴权准入闸门**：它按"单次请求估多少钱"（userQuotaReserveDefault）
// 在 userQuotaInflight 里占一个名额，返回的是"这次允许预留多少"，永远 <= 0.01（或余额本身）。
// 把它当余额用有两个必然的坑：
//   - 任何超过 0.01 的预扣都会被判成"余额不足"，功能全程不可用；
//   - 每次判定都会占上一笔预留，而调用方并不配对释放 → 余额被慢慢"锁死"。
//
// 这里只回答"够不够"这个纯事实，不占任何预留、不改任何状态。真正扣钱交给
// UserRecordUsage（它自己按 userLocks 串行化读改写）。
//
// 管理员恒为 true：与 UserCanRelay / UserRecordUsage 对管理员的既有口径一致
// （管理员的用量不参与扣费判定）。
func UserHasBalance(userID int, amount float64, ctx context.Context) (bool, error) {
	if amount <= 0 {
		return true, nil
	}
	if userID <= 0 {
		return false, fmt.Errorf("invalid user id: %d", userID)
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()

	user, err := UserGet(userID)
	if err != nil {
		return false, err
	}
	if !user.IsActive() {
		return false, fmt.Errorf("user is disabled")
	}
	if user.IsAdmin() {
		return true, nil
	}
	if err := userBillingReviewError(user.ID); err != nil {
		return false, err
	}
	user, err = UserRefreshMonthlyWindow(user.ID, ctx)
	if err != nil {
		return false, err
	}
	// 在途预留也算占用：并发提交时，前一笔还没落成实际扣费，但那笔钱已经"许出去"了。
	inflight := userQuotaInflightOf(user.ID)
	if userMonthlyActive(user) {
		return user.MonthlyLimit-user.MonthlyUsed-inflight >= amount, nil
	}
	return user.Balance-inflight >= amount, nil
}

// UserRelayRemaining 返回该用户此刻还能花多少（余额或月卡剩余，再减去所有在途预留），
// 以及是否管理员（管理员不扣费，也就没有"用完"一说，调用方据此永不断开）。
//
// 给长连接用：/v1/realtime 一次会话可能持续几十分钟，准入时的 UserCanRelay 只管"进门"，
// 会话中途每结算一份就要问一次"剩下的还够不够下一份"。与 UserHasBalance 同口径
// （同一把 lockUser、同样先刷新月卡窗口、同样扣掉在途预留），只是把差值本身交回去，
// 让调用方按"下一份"的大小自己判断。不占预留、不改余额。
func UserRelayRemaining(userID int, ctx context.Context) (float64, bool, error) {
	if userID <= 0 {
		return 0, false, fmt.Errorf("invalid user id: %d", userID)
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()

	user, err := UserGet(userID)
	if err != nil {
		return 0, false, err
	}
	if user.IsAdmin() {
		return 0, true, nil
	}
	if !user.IsActive() {
		return 0, false, fmt.Errorf("user is disabled")
	}
	if err := userBillingReviewError(user.ID); err != nil {
		return 0, false, err
	}
	user, err = UserRefreshMonthlyWindow(user.ID, ctx)
	if err != nil {
		return 0, false, err
	}
	inflight := userQuotaInflightOf(user.ID)
	if userMonthlyActive(user) {
		return user.MonthlyLimit - user.MonthlyUsed - inflight, false, nil
	}
	return user.Balance - inflight, false, nil
}

// UserBillingBucket 标记一笔扣费落在哪个资金桶。
const (
	// UserBillingBucketBalance 是余额桶（没有生效中的月卡）。
	UserBillingBucketBalance = "balance"
	// UserBillingBucketMonthly 是月卡桶（monthly_used，按日窗口累计）。
	UserBillingBucketMonthly = "monthly"
)

// UserBillingCharge 是一次扣费的**实际结果**：落在哪个桶、实扣多少、月卡窗口身份。
//
// 【为什么要把实扣额交回去】UserRecordUsage 把余额截在 0（maxFloat(...,0)），
// 所以「请求扣 5.0」不等于「实际扣了 5.0」。异步任务提交时扣、终态时退，
// 退款上限必须按实扣而不是按应扣，否则退款额 > 实扣额就是凭空造钱。
// WindowStart 是扣款那一刻的 monthly_reset_at：窗口滚过之后不能再往那个窗口退。
type UserBillingCharge struct {
	Amount      float64
	Bucket      string
	WindowStart int64
}

// Zero 报告这笔扣费是否什么都没扣（零金额 / 管理员不记账 / 余额已被截到 0）。
func (c UserBillingCharge) Zero() bool { return c.Amount <= 0 }

// UserRecordUsage 扣一笔费用，只回报成功与否（绝大多数调用方只需要这个）。
func UserRecordUsage(userID int, cost float64, ctx context.Context) error {
	_, err := UserRecordUsageDetailed(userID, cost, ctx)
	return err
}

// UserRecordUsageDetailed 与 UserRecordUsage 是同一套扣费逻辑，额外回报实扣结果。
//
// 预扣型业务（批量生图）必须拿到实扣额与桶并冻结下来，终态才能原桶、原额退回。
func UserRecordUsageDetailed(userID int, cost float64, ctx context.Context) (UserBillingCharge, error) {
	var charge UserBillingCharge
	if cost <= 0 {
		return charge, nil
	}
	// Serialise this user's read-modify-write so concurrent completions cannot lose a
	// deduction (see userLocks). Held across the DB write on purpose — the read and the
	// write must be one atomic step for this user; other users run in parallel (other shard).
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	user, err := UserGet(userID)
	if err != nil {
		return charge, err
	}
	if err := userBillingReviewError(user.ID); err != nil {
		return charge, err
	}
	p := userBillingPendingFor(user.ID)
	if p == (userBillingDelta{}) {
		fresh, paid, bodyDone, writeErr := chargeCurrentWallet(ctx, userID, cost)
		if writeErr == nil {
			userCacheMergeMoney(fresh)
			return paid, nil
		}
		if bodyDone {
			// The write may be committed. Quarantine instead of retrying it.
			userBillingSetPending(userID, userBillingDelta{review: true})
			return paid, nil // quarantined outcome must not invite a second debit
		}
		// Preserve the queued-debit contract on a pre-commit store failure.
		// The flusher only applies relative deltas, never cached endpoints.
		if fresh.ID != 0 {
			user = fresh
		}
	}
	if user.IsAdmin() {
		return charge, nil
	}
	if userMonthlyActive(user) {
		now := time.Now()
		next := nextMonthlyReset(now).Unix()
		if p.monthly > 0 && p.resetAt != user.MonthlyResetAt {
			// Admission/admin may already have opened a later daily window.
			// Yesterday's unpublished aggregate must not become today's usage.
			p.monthly, p.reset, p.oldReset = 0, false, 0
		}
		if !(user.MonthlyResetAt > now.Unix() && user.MonthlyResetAt <= next) {
			p.oldReset, p.reset, p.monthly = user.MonthlyResetAt, true, 0
			user.MonthlyResetAt, user.MonthlyUsed = next, 0
		}
		p.resetAt = user.MonthlyResetAt
		p.monthly += cost
		user.MonthlyUsed += cost
		p.floor = user.MonthlyUsed
		// 月卡桶不截零：记账额就是实扣额，窗口身份随扣费一起交回去。
		charge = UserBillingCharge{Amount: cost, Bucket: UserBillingBucketMonthly, WindowStart: p.resetAt}
	} else {
		before := user.Balance
		user.Balance = maxFloat(before-cost, 0)
		p.debit += cost
		p.ceiling = user.Balance
		// 余额桶会截零：实扣 = 扣前的余额 - 扣后的余额（>= 0）。
		charge = UserBillingCharge{Amount: roundBalance(maxFloat(before-user.Balance, 0)), Bucket: UserBillingBucketBalance}
	}
	userCache.Set(user.ID, user)
	userBillingSetPending(user.ID, p)
	// Callers treat an error as uncharged (notably precharges and realtime).
	// A queued debit is accepted: only the flusher may retry this delta.
	if err := userBillingPersistLocked(ctx, user.ID, p); err != nil {
		log.Warnf("user billing debit retained for user %d: %v", user.ID, err)
	}
	return charge, nil
}

// UserRefundUsage 是 UserRecordUsage 的反向操作：把一笔已经扣掉的费用退回。
//
// 为什么必须有它、而不是 `UserRecordUsage(userID, -cost)`：后者对 cost <= 0 直接
// 提前返回（那是它的正确防呆），拿负数调等于什么都没做——退款会**静默失败**，
// 用户付了钱拿不到东西还查不出原因。
//
// 去向与扣费严格对称：月卡有效就退回 monthly_used，否则退 balance。否则异步图片
// 任务失败时会从余额里退、却继续占着月卡用量，两边账目永远对不上。
//
// 服务端管理员（IsAdmin）不记账，与 UserRecordUsage 同一条规矩。
// 与扣费共用 lockUser：读改写的原子性与扣费是同一份保证。
func UserRefundUsage(userID int, cost float64, ctx context.Context) error {
	if cost <= 0 {
		return nil
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	user, err := UserGet(userID)
	if err != nil {
		return err
	}
	// Preserve debit/refund order, especially when either operation clamps at zero.
	if p := userBillingPendingFor(user.ID); p != (userBillingDelta{}) {
		if err := userBillingPersistLocked(ctx, user.ID, p); err != nil {
			return err
		}
	}
	var fresh model.User
	if err := db.WriteExec(ctx, func(conn *gorm.DB) error {
		return conn.Transaction(func(tx *gorm.DB) error {
			current, err := batchWalletUser(tx, userID)
			if err != nil || current.IsAdmin() {
				fresh = current
				return err
			}
			if err := rollWalletWindow(tx, &current, time.Now()); err != nil {
				return err
			}
			column, expr := "balance", gorm.Expr("balance + ?", cost)
			if userMonthlyActive(current) {
				column, expr = "monthly_used", gorm.Expr("CASE WHEN monthly_used >= ? THEN monthly_used - ? ELSE 0 END", cost, cost)
			}
			q := tx.Model(&model.User{}).Where("id = ?", user.ID)
			if err := q.Update(column, expr).Error; err != nil {
				return err
			}
			return userBillingReadMoney(tx, user.ID, &fresh)
		})
	}); err != nil {
		return fmt.Errorf("failed to refund usage: %w", err)
	}
	fresh.Balance = roundBalance(fresh.Balance)
	userCacheMergeMoney(fresh)
	return nil
}

// UserRefundFrozenUsage 按**扣款那一刻冻结**的桶与窗口退回一笔钱。
//
// 与 UserRefundUsage 的差别只有一条：桶不在退款时重新判断。扣款与退款之间用户
// 可能买了月卡、月卡到期、或跨过日切窗口；重新判断就会把余额扣的钱退到月卡、
// 或把月卡扣的钱退到余额（前者凭空多出可用余额，后者让用户白丢钱）。
//
// 月卡窗口已经滚过时无法再把额度写回那个窗口：退回余额兜底并记一条 warn 审计，
// 不静默丢弃这笔退款。退款金额由调用方保证不超过实扣额。
func UserRefundFrozenUsage(ctx context.Context, userID int, amount float64, charge UserBillingCharge) error {
	if amount <= 0 || userID <= 0 || charge.Bucket == "" {
		return nil
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	// 与扣费同一把锁、同一顺序：先冲掉内存里未落库的扣款，再退。
	if p := userBillingPendingFor(userID); p != (userBillingDelta{}) {
		if err := userBillingPersistLocked(ctx, userID, p); err != nil {
			return fmt.Errorf("failed to flush pending debit before refund: %w", err)
		}
	}
	var fresh *model.User
	var fellBack bool
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		fellBack = false
		var err error
		fresh, fellBack, err = userRefundFrozenTx(tx, userID, amount, charge)
		return err
	}); err != nil {
		return fmt.Errorf("failed to refund usage: %w", err)
	}
	if fresh != nil {
		fresh.Balance = roundBalance(fresh.Balance)
		userCacheMergeMoney(*fresh)
	}
	if fellBack {
		log.Warnf("user %d refunded %.6f to balance: the charged monthly window %d is gone",
			userID, amount, charge.WindowStart)
	}
	return nil
}
