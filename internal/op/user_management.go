package op

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func UserCreate(req model.UserCreateRequest, ctx context.Context) (model.User, error) {
	username := strings.TrimSpace(req.Username)
	if username == "" {
		return model.User{}, fmt.Errorf("username is required")
	}
	if strings.TrimSpace(req.Password) == "" {
		return model.User{}, fmt.Errorf("password is required")
	}
	role := req.Role
	if role == "" {
		role = model.UserRoleUser
	}
	status := req.Status
	if status == "" {
		status = model.UserStatusActive
	}
	if err := validateUserRoleStatus(role, status); err != nil {
		return model.User{}, err
	}

	monthlyLimit := resolveMonthlyLimit(req.MonthlyLimit, req.DailyLimit, req.DailyQuota)
	monthlyUsed := resolveMonthlyUsed(req.MonthlyUsed, req.DailyUsed)
	monthlyExpireAt, err := resolveUnixSeconds(req.MonthlyExpireAt, req.MonthlyExpireAtISO)
	if err != nil {
		return model.User{}, err
	}
	monthlyResetAt, err := resolveUnixSeconds(req.MonthlyResetAt, req.NextResetAtISO, req.MonthlyResetAtISO)
	if err != nil {
		return model.User{}, err
	}
	monthlyResetAt = ensureMonthlyResetAt(monthlyLimit, monthlyExpireAt, monthlyResetAt, time.Now())
	// 用户独立限速：负数一律拒绝；0 = 不限。窗口 0 合法（运行时就按默认 1 分钟，
	// 见 middleware 的用户层构造）——界面上的「周期空着」不应该把保存拦住。
	if err := model.ValidateRequestLimitCounts(req.RequestLimitRequests, req.RequestLimitSuccess); err != nil {
		return model.User{}, err
	}
	if err := model.ValidateRequestLimitTokens(req.RequestLimitTPM); err != nil {
		return model.User{}, err
	}
	if err := model.ValidateRequestLimitMaxConcurrent(req.RequestLimitMaxConcurrent); err != nil {
		return model.User{}, err
	}
	// 周期 0 只在「配了 RPM / TPM / 最大并发」时合法（运行时按 1 分钟）；旧形态（只配成功数 /
	// 什么都没配）保持既有校验：开着就必须 ≥ 1 分钟。
	requireWindow := req.RequestLimitEnabled && req.RequestLimitRequests <= 0 &&
		req.RequestLimitTPM <= 0 && req.RequestLimitMaxConcurrent <= 0
	if err := model.ValidateRequestLimitWindow(req.RequestLimitWindowMinutes, requireWindow); err != nil {
		return model.User{}, err
	}

	user := model.User{
		Username:                  username,
		Password:                  req.Password,
		Role:                      role,
		Status:                    status,
		Balance:                   maxFloat(req.Balance, 0),
		MonthlyLimit:              monthlyLimit,
		MonthlyUsed:               monthlyUsed,
		MonthlyExpireAt:           monthlyExpireAt,
		MonthlyResetAt:            monthlyResetAt,
		Note:                      req.Note,
		RequestLimitEnabled:       req.RequestLimitEnabled,
		RequestLimitWindowMinutes: req.RequestLimitWindowMinutes,
		RequestLimitRequests:      req.RequestLimitRequests,
		RequestLimitSuccess:       req.RequestLimitSuccess,
		RequestLimitTPM:           req.RequestLimitTPM,
		RequestLimitMaxConcurrent: req.RequestLimitMaxConcurrent,
	}
	// 口令散列在锁外做：bcrypt 慢，不应该占着 userPlanWriteMu。
	if err := user.HashPassword(); err != nil {
		return model.User{}, err
	}
	// 方案缓存预热在锁外、事务外做：冷启动那次刷新要读全表，塞进写事务里既拖长写锁，
	// 也是 SQLite BUSY_SNAPSHOT 的来源。要写的档是否仍存在/启用，随后由事务内的
	// verifyUserPlanSelectionTx 查库复核（别的实例刚停用的档照样拒）。
	if err := ensureAccessPlanCache(ctx); err != nil {
		return model.User{}, err
	}
	// 建档 + 档位绑定在**同一条事务**里写：绑定失败（档被删/停用、Key 绑定重建出错）时用户行
	// 一起回滚，不留「人建好了、档没写上」的半截账号；缓存也只在提交之后才发布。
	// 锁序：userPlanWriteMu 先（与 UserPatch 的方案写入、UserAccessPlanSet、删档/停用档、删用户
	// 同一把），且一直持到缓存发布 + 方案缓存重建之后。本函数不拿 lockUser /
	// userAdminAccessMu，不会与后面两把成环。
	// 回归：TestUserCreateRollsBackOnPlanFailure / TestAccessPlanDeleteVsUserCreateOrders。
	userPlanWriteMu.Lock()
	defer userPlanWriteMu.Unlock()
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Error; err != nil {
		return model.User{}, err
	}
	if err := tx.Create(&user).Error; err != nil {
		tx.Rollback()
		return model.User{}, fmt.Errorf("failed to create user: %w", err)
	}
	// 选档的档位校验用缓存口径（上面已预热），存在性/启用状态由 userAccessPlanSetLocked
	// 在事务内再查库复核；零绑定（未指派）仍是一条绑定都不写、主档留 0。
	selection, err := normalizeUserPlanSelection(user.ID, req.AccessPlanIDs, req.DefaultAccessPlanID, ctx)
	if err != nil {
		tx.Rollback()
		return model.User{}, err
	}
	if err := userAccessPlanSetLocked(tx, selection); err != nil {
		tx.Rollback()
		return model.User{}, err
	}
	if err := tx.Commit().Error; err != nil {
		return model.User{}, err
	}
	// 主档落库列已随事务写好（applyUserAccessPlanChangeTx 写的就是 selection.Master）；
	// 缓存是发布后的唯一读口径（UserGet 不重算绑定），发布前必须带上同一份主档，
	// 否则刚建好的人在主档列有值时缓存里恒为 0。
	user.DefaultAccessPlanID = selection.Master
	userCache.Set(user.ID, user)
	userNameIDMap.Set(normalizeUsername(user.Username), user.ID)
	// 方案缓存重建与返回值的档位挂载仍在缓存发布之后（原有次序）。
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.User{}, err
	}
	attachUserAccessPlans(&user)
	return user, nil
}

// UserUpdate 是旧的「整条」更新：请求里的每个字段都当作要写的值。
// 现在它只是把整条请求翻成 UserPatchRequest（全部字段都带上）交给 UserPatch，
// 于是和部分更新共用同一把用户锁、同一套校验，也会给余额变动记流水。
func UserUpdate(req model.UserUpdateRequest, actorID int, ctx context.Context) (model.User, error) {
	if strings.TrimSpace(req.Username) == "" {
		return model.User{}, fmt.Errorf("username is required")
	}
	patch := model.UserPatchRequest{
		ID:                 req.ID,
		Username:           &req.Username,
		Role:               &req.Role,
		Status:             &req.Status,
		Balance:            &req.Balance,
		MonthlyLimit:       &req.MonthlyLimit,
		MonthlyUsed:        &req.MonthlyUsed,
		MonthlyExpireAt:    &req.MonthlyExpireAt,
		MonthlyResetAt:     &req.MonthlyResetAt,
		DailyLimit:         req.DailyLimit,
		DailyQuota:         req.DailyQuota,
		DailyUsed:          req.DailyUsed,
		MonthlyExpireAtISO: &req.MonthlyExpireAtISO,
		MonthlyResetAtISO:  &req.MonthlyResetAtISO,
		NextResetAtISO:     &req.NextResetAtISO,
		Note:               &req.Note,
	}
	if req.AccessPlanIDs != nil {
		patch.AccessPlanIDs = &req.AccessPlanIDs
	}
	if req.DefaultAccessPlanID > 0 {
		patch.DefaultAccessPlanID = &req.DefaultAccessPlanID
	}
	return UserPatch(patch, actorID, ctx)
}

func UserDelete(id int, actorID int, ctx context.Context) error {
	// 与 UserPatch / UserAccessPlanSet / UserCreate / 删档停档同一把锁、同一方向：
	// userPlanWriteMu 先、userAdminAccessMu 后。
	// 不拿 lockUser（删整行，不需要按用户的读改写锁），因此不会与 lockUser 成环。
	// 这把锁一直持到「提交 + 清缓存 + 重建方案缓存」之后：否则方案 PATCH 能插进
	// 「已删绑定 → 未删 users」之间把绑定写回去，留下指向已不存在用户的 user_access_plans 行
	// （本库未开外键约束，数据库不会拦）。
	// 只覆盖单进程：其它实例的写不共享此锁（跨实例靠事务内 users 存在性检查与档校验兜）。
	userPlanWriteMu.Lock()
	defer userPlanWriteMu.Unlock()
	// 检查「最后一个管理员」和删除要在同一把锁里，见 userAdminAccessMu。
	userAdminAccessMu.Lock()
	defer userAdminAccessMu.Unlock()
	user, err := UserGet(id)
	if err != nil {
		return err
	}
	if err := ensureAdminKeepsAccess(user, model.UserRoleUser, model.UserStatusDisabled, actorID, ctx); err != nil {
		return err
	}
	var keyCount int64
	if err := db.GetDB().WithContext(ctx).Model(&model.APIKey{}).Where("user_id = ?", id).Count(&keyCount).Error; err != nil {
		return err
	}
	if keyCount > 0 {
		return fmt.Errorf("user still owns API keys; disable the user or move/delete keys first")
	}
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Where("user_id = ?", id).Delete(&model.UserAccessPlan{}).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to delete user access plans: %w", err)
	}
	if err := tx.Where("user_id = ?", id).Delete(&model.UserAccessSeen{}).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to delete user access records: %w", err)
	}
	if err := tx.Where("user_id = ?", id).Delete(&model.UserClientFingerprint{}).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to delete user client fingerprints: %w", err)
	}
	// A removed administrator's preferences and private annotations must
	// not survive a subsequent account using the same numeric ID.
	if err := tx.Where("admin_id = ?", id).Delete(&model.AssistantMemory{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Where("admin_id = ?", id).Delete(&model.AuditReview{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Delete(&model.User{}, id).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to delete user: %w", err)
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	userCache.Del(id)
	userNameIDMap.Del(normalizeUsername(user.Username))
	userAccessForgetPending(id)
	userClientForgetPending(id)
	_ = accessPlanRefreshCache(ctx)
	return nil
}

func UserResetPassword(id int, password string, ctx context.Context) error {
	if strings.TrimSpace(password) == "" {
		return fmt.Errorf("password is required")
	}
	user, err := UserGet(id)
	if err != nil {
		return err
	}
	user.Password = password
	if err := user.HashPassword(); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.User{}).Where("id = ?", id).Update("password", user.Password).Error; err != nil {
		return fmt.Errorf("failed to update password: %w", err)
	}
	userCache.Set(user.ID, user)
	return nil
}

func UserChangePassword(userID int, oldPassword, newPassword string) error {
	user, err := UserGet(userID)
	if err != nil {
		return err
	}
	if err := user.ComparePassword(oldPassword); err != nil {
		return fmt.Errorf("incorrect old password: %w", err)
	}
	return UserResetPassword(userID, newPassword, context.Background())
}

// UserChangeUsername 只改 username 一列。绝不走 UserUpdate 的整值写回:
// 旧实现把(在 lockUser 之外读到的)Balance / MonthlyUsed 装进一个完整
// UserUpdateRequest 再交给 UserUpdate 落库, 于是"余额 10 → 中继扣到 7 → 改名把 10
// 写回"这种丢失扣费的交错成立。给 UserUpdate 加锁也治不了这个 bug: 被写回的旧值
// 在锁外就已捕获。这里只 UPDATE username, 缓存侧在 lockUser 内重新读取最新对象后
// 只覆盖 Username 字段, 因此扣费/月卡用量字段永远不会被改名写回。
func UserChangeUsername(userID int, newUsername string) error {
	ctx := context.Background()
	username := strings.TrimSpace(newUsername)
	if username == "" {
		return fmt.Errorf("username is required")
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	user, err := UserGet(userID)
	if err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.User{}).Where("id = ?", user.ID).Update("username", username).Error; err != nil {
		return fmt.Errorf("failed to update username: %w", err)
	}
	oldUsername := user.Username
	user.Username = username
	userCache.Set(user.ID, user)
	if oldUsername != user.Username {
		userNameIDMap.Del(normalizeUsername(oldUsername))
	}
	userNameIDMap.Set(normalizeUsername(user.Username), user.ID)
	return nil
}
