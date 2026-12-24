package op

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 这一组是用户页（管理员）用到的写操作：部分更新、原子加减余额、余额流水、批量、单人用量。
//
// 共同的规矩：
//   - 改同一个用户的余额 / 月卡字段一律在 lockUser 里做，并且在事务中读取数据库用户行，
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
	if err != nil {
		mu.Unlock()
		return model.User{}, err
	}
	if selection != nil {
		// 主档列刚在事务里写过：持锁的缓存副本同步一下，别让缓存里留旧主档。
		user.DefaultAccessPlanID = selection.Master
	}
	if cached, ok := userCache.Get(user.ID); ok && cached.LastRelayAt > user.LastRelayAt {
		user.LastRelayIP, user.LastRelayAt = cached.LastRelayIP, cached.LastRelayAt
	}
	userCache.Set(user.ID, user)
	mu.Unlock()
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
