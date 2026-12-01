package op

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 这一组是用户页（管理员）用到的写操作：部分更新、原子加减余额、余额流水、批量、单人用量。
//
// 共同的规矩：
//   - 改同一个用户的余额 / 月卡字段一律在 lockUser 里做，并且从锁内读到的最新缓存出发，
//     与 UserRecordUsage 的扣费串行，不会把扣费写回成扣费前的旧值。
//   - 管理员不扣费、有月卡先扣月卡这两条只在 UserCanRelay / UserRecordUsage 里，这里不碰。
//   - 最后一个启用的管理员不能被降级或停用（ensureAdminKeepsAccess）。

var errUserBalanceNotEnough = errors.New("balance is not enough to subtract")

// ErrAccessPlanConflict 表示客户端开窗时看到的用户方案与当前值不一样（别的管理员先改了）。
// 保存方案时会带上「开窗时的旧方案」（expected_*），服务端在同一事务里比对，不一致就整条回滚。
var ErrAccessPlanConflict = errors.New("user access plans changed by someone else")

const userBalanceReasonMaxLen = 255

const userBatchMaxIDs = 500

// userAdminAccessMu 把「还剩几个启用的管理员」的检查和随后的写库绑成一步。
// 没有它，两个并发的停用（比如批量停用两个管理员）都会先数到「另外还有 1 个」，
// 然后各自写库，最后一个管理员也没了。全局锁序（唯一方向）：
// userPlanWriteMu -> lockUser -> userAdminAccessMu；
// 持有 userAdminAccessMu 时绝不再去拿 lockUser 或 userPlanWriteMu。
// UserDelete 不拿 lockUser，但同样先拿 userPlanWriteMu。
var userAdminAccessMu sync.Mutex

// userPlanWriteMu 串行化「进程内所有会改变用户-方案关系的写」：建档时写方案（UserCreate）、
// 单用户方案保存（UserPatch）、批量方案授权（UserBatch 的 set_plans，逐个走 UserAccessPlanSet）、
// 方案页的启用/停用（AccessPlanUpdate）与删除（AccessPlanDelete）、删用户（UserDelete）。
//
// 为什么用进程内互斥而不是数据库行锁：删档 / 删用户是「先删绑定行 → 再动 users」，
// 单用户保存若先锁 users 行就是相反顺序，MySQL/PG 会死锁。一把锁后顺序天然一致，
// 三种方言行为相同，零绑定用户也照样覆盖（锁的是代码路径）。
// 关键作用：它从「选档校验」一直持到事务提交之后（删用户、建档与单用户/批量方案保存还持到
// 清缓存 + 重建方案缓存之后），所以校验通过后档被删/停用、或人在这期间被删掉，在本实例内不存在。
// 它挡不住「别的实例改了档、本进程缓存没刷新」：那种靠事务内查库验档
// （verifyUserPlanSelectionTx，MySQL/PG 上带 FOR UPDATE）、插入绑定前的 users 存在性检查
// （ensureUserExistsTx）与相应的事务回滚兜住。
// 全局锁序（唯一方向）：userPlanWriteMu -> lockUser -> userAdminAccessMu。
// 共享者：UserCreate（建档+绑定）、UserPatch（写方案时）、UserAccessPlanSet（含批量的逐个写）、
// AccessPlanUpdate、AccessPlanDelete、UserDelete。
// 不共享者（本片不保证）：其它实例的写（跨实例靠事务内查库验档与 users 存在性检查兜住）。
// 保证范围：单进程内「建档 / 方案 PATCH / 批量授权 × 删用户 / 删档 / 停用档」互不交错。
var userPlanWriteMu sync.Mutex

func userActorName(actorID int) string {
	if actorID <= 0 {
		return ""
	}
	if actor, err := UserGet(actorID); err == nil {
		return actor.Username
	}
	return ""
}

func trimBalanceReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if r := []rune(reason); len(r) > userBalanceReasonMaxLen {
		reason = string(r[:userBalanceReasonMaxLen])
	}
	return reason
}

// UserPatch 只改请求里带了的字段，没带的保持原值。
//
// 用户字段、用户方案绑定、主档列与受影响 Key 的绑定在**同一条事务**里写（任务书 §1.2）：
// 要么全变，要么一个字节都不变。写库失败时连用户名、状态也不会留在半个新值上。
func UserPatch(req model.UserPatchRequest, actorID int, ctx context.Context) (model.User, error) {
	if req.ID <= 0 {
		return model.User{}, fmt.Errorf("invalid user id")
	}
	// 这次要不要写方案（与下面 selection 的条件同一口径）。
	planWrite := req.AccessPlanIDs != nil || (req.DefaultAccessPlanID != nil && *req.DefaultAccessPlanID > 0)
	// expected_* 只能与方案字段一起发：只带期望值不动方案无法在事务内原子比对，直接拒。
	if !planWrite && (req.ExpectedAccessPlanIDs != nil || req.ExpectedDefaultAccessPlanID != nil) {
		return model.User{}, fmt.Errorf("expected access plan fields require access_plan_ids or a positive default_access_plan_id")
	}
	// 方案写入的进程内串行化：从「选档校验」一直持到事务提交、缓存刷新之后。
	// 锁序：userPlanWriteMu 先、lockUser 后（见 userPlanWriteMu）。
	if planWrite {
		userPlanWriteMu.Lock()
		defer userPlanWriteMu.Unlock()
	}
	// 方案选择校验（在锁内）：不存在的档 / 停用档当场拒。
	var selection *userTierSelection
	if planWrite {
		var planIDs []int
		if req.AccessPlanIDs != nil {
			planIDs = *req.AccessPlanIDs
		}
		defaultID := 0
		if req.DefaultAccessPlanID != nil {
			defaultID = *req.DefaultAccessPlanID
		}
		if req.AccessPlanIDs != nil && len(*req.AccessPlanIDs) == 0 && defaultID <= 0 {
			// 显式清空 = 把这个人改回「未指派」：不拿站点默认顶上，也不留任何档。
			selection = &userTierSelection{UserID: req.ID}
		} else {
			normalized, err := normalizeUserPlanSelection(req.ID, planIDs, defaultID, ctx)
			if err != nil {
				// 用户已经被删的话，先按「用户不存在」报：选档缓存可能还留着旧东西，
				// 让「档不存在/停用」盖住真正的因（删用户在前）会误导调用方。
				var userExists int64
				if countErr := db.GetDB().WithContext(ctx).Model(&model.User{}).
					Where("id = ?", req.ID).Count(&userExists).Error; countErr != nil {
					return model.User{}, fmt.Errorf("failed to check user existence: %w", countErr)
				}
				if userExists == 0 {
					return model.User{}, fmt.Errorf("user %d not found", req.ID)
				}
				// 选档失败也可能是「这期间别人改了 / 删了旧方案」：能确认是冲突才报 409，
				// 否则如实报选档错误（400）。不承诺一律 409。
				if conflict := assertUserAccessPlanExpectation(db.GetDB().WithContext(ctx), req, ctx); conflict != nil {
					return model.User{}, conflict
				}
				return model.User{}, err
			}
			selection = &normalized
		}
	}

	mu := lockUser(req.ID)
	mu.Lock()
	// 「最后一个管理员」的检查和写库必须绑在同一把锁里（userAdminAccessMu 的口径）：
	// 方案同事务改造把写库挪进了外层事务，锁如果只盖到 userPatchLocked 返回，检查到提交
	// 之间就开了窗——并发批量停用时每个 goroutine 都在对方提交前点数，最后一个管理员也
	// 能被停掉。所以锁在这里拿、跨整个事务持到提交后。锁序仍是 lockUser -> userAdminAccessMu。
	adminAccessLocked := req.Role != nil || req.Status != nil
	if adminAccessLocked {
		userAdminAccessMu.Lock()
	}
	var user model.User
	var oldUsername string
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if selection != nil {
			// SQLite(WAL) 先拿整库写锁，避免「读→写」之间被别的提交作废快照（BUSY_SNAPSHOT）。
			// MySQL/PG 不能这么做：UserDelete / AccessPlanDelete 都是「绑定行 → users」。
			if tx.Dialector.Name() == "sqlite" {
				if err := beginUserPlanWriteTx(tx, req.ID); err != nil {
					return err
				}
			}
			if err := assertUserAccessPlanExpectation(tx, req, ctx); err != nil {
				return err
			}
			// users 存在性 → 验档 → 写绑定，与单用户方案保存（UserAccessPlanSet）走**同一个**
			// 事务内检查（userAccessPlanSetLocked），口径不再有两份。
			// 位置仍在 SQLite 首写（beginUserPlanWriteTx）之后，且「存在性先于验档」：用户已删要
			// 优先报缺失，不能因为顺带的档变化先报「档不存在/停用」。
			if err := userAccessPlanSetLocked(tx, *selection); err != nil {
				return err
			}
		}
		patched, previousName, err := userPatchLocked(tx, req, actorID, ctx)
		if err != nil {
			return err
		}
		user, oldUsername = patched, previousName
		return nil
	})
	if adminAccessLocked {
		userAdminAccessMu.Unlock()
	}
	mu.Unlock()
	if err != nil {
		return model.User{}, err
	}
	if selection != nil {
		// 主档列刚在事务里写过：持锁的缓存副本同步一下，别让缓存里留旧主档。
		user.DefaultAccessPlanID = selection.Master
	}
	userCache.Set(user.ID, user)
	if oldUsername != user.Username {
		userNameIDMap.Del(normalizeUsername(oldUsername))
	}
	userNameIDMap.Set(normalizeUsername(user.Username), user.ID)
	if selection != nil {
		if err := accessPlanRefreshCache(ctx); err != nil {
			return model.User{}, err
		}
	}
	if latest, err := UserGet(user.ID); err == nil {
		user = latest
	}
	attachUserAccessPlans(&user)
	return user, nil
}

// beginUserPlanWriteTx 只给 SQLite 用：让事务第一条语句就是写，先拿整库写锁。
// SQLite(WAL) 下「读 → 写」之间若有别的连接提交，本次读快照就失效（BUSY_SNAPSHOT）；
// 先空写一行 users（一定存在，零绑定也适用）把写锁拿到手，之后只会停在等锁这步（busy_timeout）。
// MySQL/PG 不能这么做：UserDelete（user.go:477–496）与 AccessPlanDelete 都是「先绑定后 users」。
func beginUserPlanWriteTx(tx *gorm.DB, userID int) error {
	if userID <= 0 {
		return fmt.Errorf("invalid user id")
	}
	if err := tx.Model(&model.User{}).Where("id = ?", userID).
		UpdateColumn("default_access_plan_id", gorm.Expr("default_access_plan_id")).Error; err != nil {
		return fmt.Errorf("failed to take plan write lock: %w", err)
	}
	return nil
}

// assertUserAccessPlanExpectation 与读接口 attachUserAccessPlans 同口径比对旧方案：
// 零绑定时主档取 users 落库列；有绑定时只看缓存中存在的档，主档取默认标记里 ID 最大者。
// conn 可以是事务 tx（权威判定）或 db.GetDB()（选档失败后的重检）。
func assertUserAccessPlanExpectation(conn *gorm.DB, req model.UserPatchRequest, ctx context.Context) error {
	if req.ExpectedAccessPlanIDs == nil && req.ExpectedDefaultAccessPlanID == nil {
		return nil
	}
	if err := ensureAccessPlanCache(ctx); err != nil {
		return err
	}
	var rows []model.UserAccessPlan
	if err := conn.Where("user_id = ?", req.ID).Find(&rows).Error; err != nil {
		return fmt.Errorf("failed to load user access plans: %w", err)
	}
	current := make(map[int]struct{}, len(rows))
	currentMaster := 0
	if len(rows) == 0 {
		var stored model.User
		if err := conn.Select("default_access_plan_id").Where("id = ?", req.ID).Take(&stored).Error; err != nil {
			return fmt.Errorf("failed to load user master plan: %w", err)
		}
		currentMaster = stored.DefaultAccessPlanID
	} else {
		for _, row := range rows {
			if _, ok := accessPlanCache.Get(row.AccessPlanID); !ok {
				continue
			}
			current[row.AccessPlanID] = struct{}{}
			if row.IsDefault && row.AccessPlanID > currentMaster {
				currentMaster = row.AccessPlanID
			}
		}
	}
	if req.ExpectedDefaultAccessPlanID != nil && *req.ExpectedDefaultAccessPlanID != currentMaster {
		return ErrAccessPlanConflict
	}
	if req.ExpectedAccessPlanIDs == nil {
		return nil
	}
	expected := make(map[int]struct{}, len(*req.ExpectedAccessPlanIDs))
	for _, id := range *req.ExpectedAccessPlanIDs {
		if id > 0 {
			expected[id] = struct{}{}
		}
	}
	if len(expected) != len(current) {
		return ErrAccessPlanConflict
	}
	for id := range expected {
		if _, ok := current[id]; !ok {
			return ErrAccessPlanConflict
		}
	}
	return nil
}

// ensureUserExistsTx 直查 users 行确认这个人还在：不信缓存（删在先时 userCache 已清，但**非方案
// PATCH** 可能把已删用户的旧缓存条目重新发布，userPatchLocked 的 UserGet 于是还能拿到人，绑定就会
// 被插进一个不存在的用户名下），也不拿 UPDATE 的 RowsAffected 当存在性判断。
// 本库没开外键约束，数据库不会拦这种孤儿行，这道关是最后一道。
// 调用方必须已经开好事务，且按「存在性先于验档」的顺序调用（用户已删要优先报缺失）。
func ensureUserExistsTx(tx *gorm.DB, userID int) error {
	if tx == nil {
		return fmt.Errorf("transaction is required")
	}
	if userID <= 0 {
		return fmt.Errorf("invalid user id")
	}
	var count int64
	if err := tx.Model(&model.User{}).Where("id = ?", userID).Count(&count).Error; err != nil {
		return fmt.Errorf("failed to check user existence: %w", err)
	}
	if count == 0 {
		return fmt.Errorf("user %d not found", userID)
	}
	return nil
}

// verifyUserPlanSelectionTx 查库确认要写的档都在且启用；MySQL/PG 上 FOR UPDATE 锁住它们，
// 使「验档 → 写绑定」在事务内原子（SQLite 不支持 FOR UPDATE，已持整库写锁）。
func verifyUserPlanSelectionTx(tx *gorm.DB, selection userTierSelection) error {
	if len(selection.PlanIDs) == 0 && selection.Master <= 0 {
		return nil
	}
	ids := make([]int, 0, len(selection.PlanIDs)+1)
	ids = append(ids, selection.PlanIDs...)
	if selection.Master > 0 {
		ids = append(ids, selection.Master)
	}
	q := tx.Model(&model.AccessPlan{}).Select("id", "enabled").Where("id IN ?", ids)
	if tx.Dialector.Name() != "sqlite" {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var rows []model.AccessPlan
	if err := q.Find(&rows).Error; err != nil {
		return fmt.Errorf("failed to load access plans: %w", err)
	}
	usable := make(map[int]struct{}, len(rows))
	for _, row := range rows {
		if !row.Enabled {
			return fmt.Errorf("access plan %d not found or disabled", row.ID)
		}
		usable[row.ID] = struct{}{}
	}
	for _, id := range ids {
		if _, ok := usable[id]; !ok {
			return fmt.Errorf("access plan %d not found or disabled", id)
		}
	}
	return nil
}

func userPatchLocked(tx *gorm.DB, req model.UserPatchRequest, actorID int, ctx context.Context) (model.User, string, error) {
	// userAdminAccessMu 由外层 UserPatch 在事务前就位（见那里的注）：这里不能再拿，
	// Go 的 sync.Mutex 不可重入，再拿就是死锁。
	user, err := UserGet(req.ID)
	if err != nil {
		return model.User{}, "", err
	}
	oldUsername := user.Username
	updates := map[string]any{}

	if req.Username != nil {
		username := strings.TrimSpace(*req.Username)
		if username == "" {
			return model.User{}, "", fmt.Errorf("username is required")
		}
		if username != user.Username {
			if otherID, ok := userNameIDMap.Get(normalizeUsername(username)); ok && otherID != user.ID {
				return model.User{}, "", fmt.Errorf("username already exists")
			}
		}
		user.Username = username
		updates["username"] = username
	}

	role, status := user.Role, user.Status
	if req.Role != nil {
		role = *req.Role
		if role == "" {
			role = model.UserRoleUser
		}
	}
	if req.Status != nil {
		status = *req.Status
		if status == "" {
			status = model.UserStatusActive
		}
	}
	if req.Role != nil || req.Status != nil {
		if err := validateUserRoleStatus(role, status); err != nil {
			return model.User{}, "", err
		}
		if err := ensureAdminKeepsAccess(user, role, status, actorID, ctx); err != nil {
			return model.User{}, "", err
		}
		user.Role, user.Status = role, status
		updates["role"] = role
		updates["status"] = status
	}

	if req.Note != nil {
		user.Note = *req.Note
		updates["note"] = user.Note
	}

	monthlyTouched := false
	if req.DailyQuota != nil || req.DailyLimit != nil || req.MonthlyLimit != nil {
		current := user.MonthlyLimit
		if req.MonthlyLimit != nil {
			current = *req.MonthlyLimit
		}
		user.MonthlyLimit = resolveMonthlyLimit(current, req.DailyLimit, req.DailyQuota)
		monthlyTouched = true
	}
	if req.DailyUsed != nil || req.MonthlyUsed != nil {
		current := user.MonthlyUsed
		if req.MonthlyUsed != nil {
			current = *req.MonthlyUsed
		}
		user.MonthlyUsed = resolveMonthlyUsed(current, req.DailyUsed)
		updates["monthly_used"] = user.MonthlyUsed
	}
	if expireAt, ok, err := patchUnix(req.MonthlyExpireAt, req.MonthlyExpireAtISO); err != nil {
		return model.User{}, "", err
	} else if ok {
		user.MonthlyExpireAt = expireAt
		monthlyTouched = true
	}
	if resetAt, ok, err := patchUnix(req.MonthlyResetAt, req.NextResetAtISO, req.MonthlyResetAtISO); err != nil {
		return model.User{}, "", err
	} else if ok {
		user.MonthlyResetAt = resetAt
		monthlyTouched = true
	}
	if monthlyTouched {
		user.MonthlyResetAt = ensureMonthlyResetAt(user.MonthlyLimit, user.MonthlyExpireAt, user.MonthlyResetAt, time.Now())
		updates["monthly_limit"] = user.MonthlyLimit
		updates["monthly_expire_at"] = user.MonthlyExpireAt
		updates["monthly_reset_at"] = user.MonthlyResetAt
	}

	var balanceLog *model.UserBalanceLog
	if req.Balance != nil {
		next := maxFloat(*req.Balance, 0)
		if next != user.Balance {
			reason := "保存资料时直接改"
			if req.BalanceReason != nil && strings.TrimSpace(*req.BalanceReason) != "" {
				reason = trimBalanceReason(*req.BalanceReason)
			}
			balanceLog = &model.UserBalanceLog{
				UserID:        user.ID,
				ActorID:       actorID,
				ActorName:     userActorName(actorID),
				Mode:          model.UserBalanceModeSet,
				Delta:         roundBalance(next - user.Balance),
				BalanceBefore: user.Balance,
				BalanceAfter:  next,
				Reason:        reason,
			}
			user.Balance = next
			updates["balance"] = next
		}
	}

	// 请求次数限制的单用户例外（最高优先级层）：nil = 不改。每一项都先校验收到的值，
	// 再按「改完之后」的组合校验一次（开关打开时周期必须 ≥ 1 分钟）；负数直接报错，
	// 不收敛成 0 —— 那会把「填错了」静默变成「不限」。
	requestLimitTouched := false
	if req.RequestLimitEnabled != nil {
		user.RequestLimitEnabled = *req.RequestLimitEnabled
		updates["request_limit_enabled"] = user.RequestLimitEnabled
		requestLimitTouched = true
	}
	if req.RequestLimitWindowMinutes != nil {
		if err := model.ValidateRequestLimitWindow(*req.RequestLimitWindowMinutes, false); err != nil {
			return model.User{}, "", err
		}
		user.RequestLimitWindowMinutes = *req.RequestLimitWindowMinutes
		updates["request_limit_window_minutes"] = user.RequestLimitWindowMinutes
		requestLimitTouched = true
	}
	if req.RequestLimitRequests != nil || req.RequestLimitSuccess != nil {
		nextRequests, nextSuccess := user.RequestLimitRequests, user.RequestLimitSuccess
		if req.RequestLimitRequests != nil {
			nextRequests = *req.RequestLimitRequests
		}
		if req.RequestLimitSuccess != nil {
			nextSuccess = *req.RequestLimitSuccess
		}
		if err := model.ValidateRequestLimitCounts(nextRequests, nextSuccess); err != nil {
			return model.User{}, "", err
		}
		user.RequestLimitRequests = nextRequests
		user.RequestLimitSuccess = nextSuccess
		updates["request_limit_requests"] = nextRequests
		updates["request_limit_success"] = nextSuccess
		requestLimitTouched = true
	}
	if requestLimitTouched {
		// 这一层真的启用了才要求周期合法：未启用时 0 只是「还没填」，闸门会回退到全站默认周期。
		if err := model.ValidateRequestLimitWindow(user.RequestLimitWindowMinutes, user.RequestLimitEnabled); err != nil {
			return model.User{}, "", err
		}
	}

	if len(updates) > 0 {
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Updates(updates).Error; err != nil {
			return model.User{}, "", fmt.Errorf("failed to update user: %w", err)
		}
		if balanceLog != nil {
			if err := tx.Create(balanceLog).Error; err != nil {
				return model.User{}, "", fmt.Errorf("failed to record balance change: %w", err)
			}
		}
	}
	return user, oldUsername, nil
}

// patchUnix 解析一个可选的时间字段：任一 ISO 别名非空就用它，否则用原始秒数；都没带返回 ok=false。
func patchUnix(raw *int64, aliases ...*string) (int64, bool, error) {
	for _, alias := range aliases {
		if alias == nil || strings.TrimSpace(*alias) == "" {
			continue
		}
		parsed, err := parseUnixSecondsAlias(strings.TrimSpace(*alias))
		if err != nil {
			return 0, false, err
		}
		return maxInt64(parsed, 0), true, nil
	}
	if raw != nil {
		return maxInt64(*raw, 0), true, nil
	}
	return 0, false, nil
}

// UserBalanceAdjust 加 / 减 / 直接改成余额，并记一条流水。
//
// 加和减是一条 `UPDATE users SET balance = balance + ? WHERE id = ? [AND balance + ? >= 0]`：
// 数据库在一条语句里读写，哪怕同一时刻有请求在扣费，也不会把扣费盖掉；减到负数直接报错、
// 一分不动。锁内执行是为了让进程内的缓存（扣费判断读的就是它）和库里的值保持一致。
func UserBalanceAdjust(req model.UserBalanceAdjustRequest, actorID int, ctx context.Context) (model.User, model.UserBalanceLog, error) {
	if req.ID <= 0 {
		return model.User{}, model.UserBalanceLog{}, fmt.Errorf("invalid user id")
	}
	amount := req.Amount
	if math.IsNaN(amount) || math.IsInf(amount, 0) {
		return model.User{}, model.UserBalanceLog{}, fmt.Errorf("invalid amount")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case model.UserBalanceModeAdd, model.UserBalanceModeSubtract:
		if amount <= 0 {
			return model.User{}, model.UserBalanceLog{}, fmt.Errorf("amount must be positive")
		}
	case model.UserBalanceModeSet:
		if amount < 0 {
			return model.User{}, model.UserBalanceLog{}, fmt.Errorf("balance cannot be negative")
		}
	default:
		return model.User{}, model.UserBalanceLog{}, fmt.Errorf("invalid mode, expected add, subtract or set")
	}
	amount = roundBalance(amount)

	mu := lockUser(req.ID)
	mu.Lock()
	defer mu.Unlock()
	user, err := UserGet(req.ID)
	if err != nil {
		return model.User{}, model.UserBalanceLog{}, err
	}

	entry := model.UserBalanceLog{
		UserID:    user.ID,
		ActorID:   actorID,
		ActorName: userActorName(actorID),
		Mode:      mode,
		Reason:    trimBalanceReason(req.Reason),
	}
	err = db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var before float64
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Pluck("balance", &before).Error; err != nil {
			return err
		}
		switch mode {
		case model.UserBalanceModeSet:
			if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Update("balance", amount).Error; err != nil {
				return fmt.Errorf("failed to set balance: %w", err)
			}
		default:
			delta := amount
			query := tx.Model(&model.User{}).Where("id = ?", user.ID)
			if mode == model.UserBalanceModeSubtract {
				delta = -amount
				query = query.Where("balance + ? >= 0", delta)
			}
			res := query.Update("balance", gorm.Expr("balance + ?", delta))
			if res.Error != nil {
				return fmt.Errorf("failed to adjust balance: %w", res.Error)
			}
			if res.RowsAffected == 0 {
				return errUserBalanceNotEnough
			}
		}
		var after float64
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Pluck("balance", &after).Error; err != nil {
			return err
		}
		entry.BalanceBefore = before
		entry.BalanceAfter = after
		entry.Delta = roundBalance(after - before)
		return tx.Create(&entry).Error
	})
	if err != nil {
		return model.User{}, model.UserBalanceLog{}, err
	}
	user.Balance = entry.BalanceAfter
	userCache.Set(user.ID, user)
	attachUserAccessPlans(&user)
	return user, entry, nil
}

// UserBalanceLogList 返回某个用户最近的余额流水（新的在前）。
func UserBalanceLogList(userID int, limit int, ctx context.Context) ([]model.UserBalanceLog, error) {
	if userID <= 0 {
		return nil, fmt.Errorf("invalid user id")
	}
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	logs := make([]model.UserBalanceLog, 0)
	err := db.GetDB().WithContext(ctx).
		Where("user_id = ?", userID).
		Order("id DESC").
		Limit(limit).
		Find(&logs).Error
	return logs, err
}

// UserBatch 对一批用户做同一件事，逐个执行、逐个报结果。
// 逐个走单人的同一条路径，所以单人的所有规矩（最后一个管理员、不能停用自己、有 Key 不能删）照样生效。
func UserBatch(req model.UserBatchRequest, actorID int, ctx context.Context) (model.UserBatchResult, error) {
	ids := make([]int, 0, len(req.IDs))
	seen := make(map[int]struct{}, len(req.IDs))
	for _, id := range req.IDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return model.UserBatchResult{}, fmt.Errorf("no user selected")
	}
	if len(ids) > userBatchMaxIDs {
		return model.UserBatchResult{}, fmt.Errorf("too many users in one batch (max %d)", userBatchMaxIDs)
	}

	var apply func(id int) error
	switch req.Action {
	case model.UserBatchEnable, model.UserBatchDisable:
		status := model.UserStatusActive
		if req.Action == model.UserBatchDisable {
			status = model.UserStatusDisabled
		}
		apply = func(id int) error {
			_, err := UserPatch(model.UserPatchRequest{ID: id, Status: &status}, actorID, ctx)
			return err
		}
	case model.UserBatchAddBalance:
		if !(req.Amount > 0) || math.IsInf(req.Amount, 0) {
			return model.UserBatchResult{}, fmt.Errorf("amount must be positive")
		}
		apply = func(id int) error {
			_, _, err := UserBalanceAdjust(model.UserBalanceAdjustRequest{
				ID:     id,
				Mode:   model.UserBalanceModeAdd,
				Amount: req.Amount,
				Reason: req.Reason,
			}, actorID, ctx)
			return err
		}
	case model.UserBatchSetPlans:
		if len(req.AccessPlanIDs) == 0 {
			return model.UserBatchResult{}, fmt.Errorf("access_plan_ids is required")
		}
		apply = func(id int) error {
			// 逐个走带 userPlanWriteMu 的公开入口：批量因此与建档、方案 PATCH、删档/停用档串行化，
			// 但每个人仍单独提交、单独报结果（一个人失败不拖累其他人，也不合并成一次大事务）。
			return UserAccessPlanSet(id, req.AccessPlanIDs, req.DefaultAccessPlanID, ctx)
		}
	case model.UserBatchDelete:
		apply = func(id int) error {
			return UserDelete(id, actorID, ctx)
		}
	default:
		return model.UserBatchResult{}, fmt.Errorf("invalid action")
	}

	result := model.UserBatchResult{Done: make([]int, 0, len(ids)), Failed: make([]model.UserBatchFailure, 0)}
	for _, id := range ids {
		if err := apply(id); err != nil {
			result.Failed = append(result.Failed, model.UserBatchFailure{ID: id, Error: err.Error()})
			continue
		}
		result.Done = append(result.Done, id)
	}
	return result, nil
}

const (
	UserUsageRangeToday = "today"
	UserUsageRange7d    = "7d"
	UserUsageRange30d   = "30d"
	UserUsageRangeAll   = "all"

	// 「全部」时每天花费图只画最近 30 天（总数仍是全部）。
	userUsageAllChartDays = 30
	userUsageTopModels    = 5
)

func userUsageWindow(rangeKey string, now time.Time) (start int64, chartDays int, err error) {
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch rangeKey {
	case UserUsageRangeToday:
		return midnight.Unix(), 1, nil
	case UserUsageRange7d, "":
		return midnight.AddDate(0, 0, -6).Unix(), 7, nil
	case UserUsageRange30d:
		return midnight.AddDate(0, 0, -29).Unix(), 30, nil
	case UserUsageRangeAll:
		return 0, userUsageAllChartDays, nil
	default:
		return 0, 0, fmt.Errorf("invalid range, expected today, 7d, 30d or all")
	}
}

// UserUsage 算一个用户在一段时间里的用量：总数、每天花费、常用模型。
// 与 computeModelRequestRank 同一个口径：库里的日志 + 还没落库的内存日志，
// 同样跳过 relayLogExcludedFromModelTelemetry 排除的行，花费用 modelRankLogCost。
func UserUsage(userID int, rangeKey string, ctx context.Context) (model.UserUsageResponse, error) {
	return userUsageAt(userID, rangeKey, time.Now(), ctx)
}

func userUsageAt(userID int, rangeKey string, now time.Time, ctx context.Context) (model.UserUsageResponse, error) {
	if userID <= 0 {
		return model.UserUsageResponse{}, fmt.Errorf("invalid user id")
	}
	if _, err := UserGet(userID); err != nil {
		return model.UserUsageResponse{}, err
	}
	out, err := relayUsageAt("user_id", userID, rangeKey, now, ctx)
	out.UserID = userID
	return out, err
}

// relayUsageAt 按日志的某一列（user_id / api_key_id）汇总一段时间的用量。
// 用户「用量」页和 Key「用量」页共用这一套口径。
func relayUsageAt(column string, id int, rangeKey string, now time.Time, ctx context.Context) (model.UserUsageResponse, error) {
	match := func(l model.RelayLog) bool { return l.UserID == id }
	switch column {
	case "user_id":
	case "api_key_id":
		match = func(l model.RelayLog) bool { return l.APIKeyID == id }
	default:
		return model.UserUsageResponse{}, fmt.Errorf("invalid usage column %q", column)
	}
	start, chartDays, err := userUsageWindow(rangeKey, now)
	if err != nil {
		return model.UserUsageResponse{}, err
	}
	if rangeKey == "" {
		rangeKey = UserUsageRange7d
	}

	var dbLogs []model.RelayLog
	query := db.GetDB().WithContext(ctx).
		Model(&model.RelayLog{}).
		Select(
			"id", "time", "user_id",
			"request_model_name", "actual_model_name", "billing_model",
			"input_tokens", "output_tokens",
			"cost", "final_input_cost", "final_output_cost", "final_cache_read_cost", "final_cache_write_cost",
			"error", "error_code", "error_strategy", "api_key_id",
		).
		Where(column+" = ?", id)
	if start > 0 {
		query = query.Where("time >= ?", start)
	}
	if err := query.Find(&dbLogs).Error; err != nil {
		return model.UserUsageResponse{}, err
	}

	seen := make(map[int64]struct{}, len(dbLogs))
	logs := make([]model.RelayLog, 0, len(dbLogs))
	for _, l := range dbLogs {
		seen[l.ID] = struct{}{}
		logs = append(logs, l)
	}
	relayLogCacheLock.Lock()
	for _, l := range relayLogCache {
		if !match(l) || l.Time < start {
			continue
		}
		if _, ok := seen[l.ID]; ok {
			continue
		}
		logs = append(logs, l)
	}
	relayLogCacheLock.Unlock()

	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	days := make([]model.UserUsageDay, chartDays)
	dayIndex := make(map[string]int, chartDays)
	for i := 0; i < chartDays; i++ {
		d := today.AddDate(0, 0, i-(chartDays-1)).Format("2006-01-02")
		days[i] = model.UserUsageDay{Date: d}
		dayIndex[d] = i
	}

	out := model.UserUsageResponse{Range: rangeKey, Start: start, End: now.Unix()}
	models := make(map[string]*model.UserUsageModel)
	for _, l := range logs {
		if relayLogExcludedFromModelTelemetry(l) {
			continue
		}
		cost := modelRankLogCost(l)
		if strings.TrimSpace(l.Error) == "" {
			out.RequestSuccess++
		} else {
			out.RequestFailed++
		}
		out.InputTokens += int64(l.InputTokens)
		out.OutputTokens += int64(l.OutputTokens)
		out.TotalCost += cost

		if i, ok := dayIndex[time.Unix(l.Time, 0).In(loc).Format("2006-01-02")]; ok {
			days[i].Requests++
			days[i].Cost += cost
		}
		name := modelRankRequestedModelName(l)
		m := models[name]
		if m == nil {
			m = &model.UserUsageModel{Model: name}
			models[name] = m
		}
		m.Requests++
		m.Tokens += int64(l.InputTokens) + int64(l.OutputTokens)
		m.Cost += cost
	}
	out.Daily = days
	out.TopModels = make([]model.UserUsageModel, 0, len(models))
	for _, m := range models {
		out.TopModels = append(out.TopModels, *m)
	}
	sort.Slice(out.TopModels, func(i, j int) bool {
		a, b := out.TopModels[i], out.TopModels[j]
		if a.Cost != b.Cost {
			return a.Cost > b.Cost
		}
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		return a.Model < b.Model
	})
	if len(out.TopModels) > userUsageTopModels {
		out.TopModels = out.TopModels[:userUsageTopModels]
	}
	return out, nil
}
