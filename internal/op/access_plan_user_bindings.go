package op

import (
	"context"
	"fmt"
	"sort"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
)

// userTierSelection 是一次「用户主档 + 附加档」选择，已经过 normalizeUserPlanSelection 校验。
// PlanIDs 是用户可用的全部档（主档 + 管理员逐项授予的附加档），Master 是唯一主档
// （0 = 主档待确认：此时绑定里一条默认标记都没有）。
type userTierSelection struct {
	UserID  int
	PlanIDs []int
	Master  int
}

// normalizeUserPlanSelection 把一次选档请求收敛成「去重 + 存在且启用 + 主档必须在集合里」。
//
// 三条硬口径：
//  1. 不可用档一律拒绝（不存在 / 已停用），不静默丢弃；
//  2. 主档绝不猜：只有请求里点名的那个才算，没点名就是待确认（Master = 0），
//     不按价格、ID 顺序、绑定顺序或站点默认挑一个；
//  3. 完全没有给档（planIDs 为空且没有默认）= **未指派**：一条绑定都不写、主档留 0，
//     绝不拿站点默认方案当授权写进库（任务书 §1.1：未指派必须与已授予显式区分）。
//     站点默认只允许作为管理界面的**预选显示**，发起路由请求时只读已授档位 —— 写入端
//     一旦按站点默认补一行，从没被管理员授予过任何档的用户/Key 就凭空「持有」了一个
//     还没人配成员的档：选路据此走硬边界（档内没有这个模型 → 404，且永不回落模型池），
//     所有未显式授权的存量请求会被整体打成 404。
func normalizeUserPlanSelection(userID int, planIDs []int, defaultPlanID int, ctx context.Context) (userTierSelection, error) {
	if userID <= 0 {
		return userTierSelection{}, fmt.Errorf("invalid user id")
	}
	if err := ensureAccessPlanCache(ctx); err != nil {
		return userTierSelection{}, err
	}
	seen := make(map[int]struct{}, len(planIDs)+1)
	ids := make([]int, 0, len(planIDs)+1)
	for _, id := range planIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	master := 0
	if defaultPlanID > 0 {
		master = defaultPlanID
		if _, ok := seen[defaultPlanID]; !ok {
			seen[defaultPlanID] = struct{}{}
			ids = append(ids, defaultPlanID)
		}
	}
	if len(ids) == 0 {
		// 未指派：不写任何绑定、主档 0（applyUserAccessPlanChangeTx 会把这个人的旧绑定清空）。
		return userTierSelection{UserID: userID}, nil
	}
	for _, id := range ids {
		plan, ok := accessPlanCache.Get(id)
		if !ok || !plan.Enabled {
			return userTierSelection{}, fmt.Errorf("access plan %d not found or disabled", id)
		}
	}
	sort.Ints(ids)
	return userTierSelection{UserID: userID, PlanIDs: ids, Master: master}, nil
}

// applyUserAccessPlanChangeTx 在**同一个事务**里写用户档位的三处事实：
//  1. user_access_plans（主档 + 附加档）；
//  2. users.default_access_plan_id（主档落库列）；
//  3. 该用户名下受影响 Key 的绑定（跟随主档 / 显式绑定只留仍授权项）。
//
// 任何一步失败整体回滚：用户信息、用户绑定与 Key 绑定不会一半新一半旧
// （降档写到一半就报错的场景就是这条事务兜住的）。
func applyUserAccessPlanChangeTx(tx *gorm.DB, selection userTierSelection) error {
	if tx == nil {
		return fmt.Errorf("transaction is required")
	}
	if selection.UserID <= 0 {
		return fmt.Errorf("invalid user id")
	}
	if err := tx.Where("user_id = ?", selection.UserID).Delete(&model.UserAccessPlan{}).Error; err != nil {
		return fmt.Errorf("failed to rewrite user access plans: %w", err)
	}
	if len(selection.PlanIDs) > 0 {
		rows := make([]model.UserAccessPlan, 0, len(selection.PlanIDs))
		for _, id := range selection.PlanIDs {
			rows = append(rows, model.UserAccessPlan{
				UserID:       selection.UserID,
				AccessPlanID: id,
				IsDefault:    id == selection.Master,
			})
		}
		if err := tx.Create(&rows).Error; err != nil {
			return fmt.Errorf("failed to write user access plans: %w", err)
		}
	}
	if err := tx.Model(&model.User{}).
		Where("id = ?", selection.UserID).
		Update("default_access_plan_id", selection.Master).Error; err != nil {
		return fmt.Errorf("failed to write user master plan: %w", err)
	}
	return rebuildUserKeyBindingsTx(tx, selection)
}

// rebuildUserKeyBindingsTx 按新授权重建该用户名下 Key 的绑定（与用户主档同一个事务）。
//
//   - 跟随主档的 Key（AccessPlanFollowsUser，含从未绑定过的 Key）：物化成**唯一主档**；
//     主档待确认时清空绑定（进「待配置」，不拿附加档或站点默认顶上）；
//   - 显式绑定的 Key：只保留主人当前仍授权的项；默认项失效就不再写默认（待配置），
//     后续请求继续被拒，直到管理员重新设主档；已停用方案的绑定在主人仍授权时保留。
//
// 只写真正变了的 Key：同一条主档重写（例如只改了备注）不该在 Key 绑定表上制造写风暴。
func rebuildUserKeyBindingsTx(tx *gorm.DB, selection userTierSelection) error {
	var keys []model.APIKey
	if err := tx.Select("id", "user_id", "access_plan_follows_user").
		Where("user_id = ?", selection.UserID).
		Find(&keys).Error; err != nil {
		return fmt.Errorf("failed to load user API keys: %w", err)
	}
	if len(keys) == 0 {
		return nil
	}
	keyIDs := make([]int, 0, len(keys))
	for _, key := range keys {
		keyIDs = append(keyIDs, key.ID)
	}
	var current []model.APIKeyAccessPlan
	if err := tx.Where("api_key_id IN ?", keyIDs).Find(&current).Error; err != nil {
		return fmt.Errorf("failed to load key access plans: %w", err)
	}
	byKey := make(map[int][]model.APIKeyAccessPlan, len(keys))
	for _, binding := range current {
		byKey[binding.APIKeyID] = append(byKey[binding.APIKeyID], binding)
	}
	allowed := make(map[int]struct{}, len(selection.PlanIDs))
	for _, id := range selection.PlanIDs {
		allowed[id] = struct{}{}
	}
	for _, key := range keys {
		existing := byKey[key.ID]
		next := make([]model.APIKeyAccessPlan, 0, len(existing)+1)
		if key.AccessPlanFollowsUser || len(existing) == 0 {
			if selection.Master > 0 {
				next = append(next, model.APIKeyAccessPlan{APIKeyID: key.ID, AccessPlanID: selection.Master, IsDefault: true})
			}
		} else {
			for _, binding := range existing {
				if _, ok := allowed[binding.AccessPlanID]; !ok {
					continue
				}
				next = append(next, model.APIKeyAccessPlan{
					APIKeyID:     key.ID,
					AccessPlanID: binding.AccessPlanID,
					// 默认项只有仍授权才保留；否则这条 Key 进「待配置」（没有默认）。
					IsDefault: binding.IsDefault && selection.Master == binding.AccessPlanID,
				})
			}
		}
		if keyBindingsEqual(existing, next) {
			continue
		}
		if err := tx.Where("api_key_id = ?", key.ID).Delete(&model.APIKeyAccessPlan{}).Error; err != nil {
			return fmt.Errorf("failed to rewrite key %d access plans: %w", key.ID, err)
		}
		if len(next) == 0 {
			continue
		}
		if err := tx.Create(&next).Error; err != nil {
			return fmt.Errorf("failed to write key %d access plans: %w", key.ID, err)
		}
	}
	return nil
}

// keyBindingsEqual 报告两组 Key 绑定是否等价（方案 ID 集合 + 默认项相同）。
func keyBindingsEqual(current, next []model.APIKeyAccessPlan) bool {
	if len(current) != len(next) {
		return false
	}
	set := func(rows []model.APIKeyAccessPlan) map[int]bool {
		out := make(map[int]bool, len(rows))
		for _, row := range rows {
			out[row.AccessPlanID] = out[row.AccessPlanID] || row.IsDefault
		}
		return out
	}
	a, b := set(current), set(next)
	if len(a) != len(b) {
		return false
	}
	for id, isDefault := range a {
		if other, ok := b[id]; !ok || other != isDefault {
			return false
		}
	}
	return true
}

// UserAccessPlanSet 写入一个用户的可用档与主档（单事务原子写：用户绑定 + 主档列 + 受影响 Key）。
//
// 进程内串行化：它与 UserPatch 的方案写入、UserCreate 的建档+绑定、AccessPlanUpdate（启用/停用）、
// AccessPlanDelete、UserDelete 共用同一把 userPlanWriteMu，并从「选档校验」一直持到事务提交、
// 方案缓存重建之后才放（defer 在函数末尾）。锁序仍是 userPlanWriteMu -> lockUser ->
// userAdminAccessMu；本函数不拿后两把，不会成环。
// 批量（UserBatch 的 set_plans）逐个调本函数，所以同样被这把锁串行化，且每个人仍各自提交、
// 各自报结果（一个人失败不拖累其他人，也不合并成一次大事务）。
func UserAccessPlanSet(userID int, planIDs []int, defaultPlanID int, ctx context.Context) error {
	if userID <= 0 {
		return fmt.Errorf("invalid user id")
	}
	userPlanWriteMu.Lock()
	defer userPlanWriteMu.Unlock()
	// 缓存层的快速失败保持原口径：人不存在就直接报 user not found，不进事务。
	if _, err := UserGet(userID); err != nil {
		return err
	}
	selection, err := normalizeUserPlanSelection(userID, planIDs, defaultPlanID, ctx)
	if err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// SQLite(WAL)：首条语句必须是写，先拿整库写锁（理由同 UserPatch / beginUserPlanWriteTx）。
		// 这个探测必须留在调用方这里：它只在事务的**第一条语句**位置有效。
		if tx.Dialector.Name() == "sqlite" {
			if err := beginUserPlanWriteTx(tx, userID); err != nil {
				return err
			}
		}
		return userAccessPlanSetLocked(tx, selection)
	}); err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

// userAccessPlanSetLocked 在**调用方已持有 userPlanWriteMu、且事务已开**的前提下，把一次选档
// 落进库：事务内先确认 users 行还在（ensureUserExistsTx），再按方言验档
// （verifyUserPlanSelectionTx，MySQL/PG 上 FOR UPDATE 锁住档行），最后写绑定 + 主档列 +
// 受影响 Key（applyUserAccessPlanChangeTx）。三道关与 UserPatch 的方案写入完全同源。
//
// 调用方约定：这里绝不再拿 userPlanWriteMu（sync.Mutex 不可重入，再拿就是死锁）；SQLite 的
// 首写探测也不放在这里 —— 探测只在事务第一条语句位置有效，得由调用方按自己的语句顺序做。
func userAccessPlanSetLocked(tx *gorm.DB, selection userTierSelection) error {
	if tx == nil {
		return fmt.Errorf("transaction is required")
	}
	if err := ensureUserExistsTx(tx, selection.UserID); err != nil {
		return err
	}
	if err := verifyUserPlanSelectionTx(tx, selection); err != nil {
		return err
	}
	return applyUserAccessPlanChangeTx(tx, selection)
}

// userMasterPlanID 只认「唯一且启用」的默认标记（主档），不按 ID 顺序猜。
// 多个默认、默认指向停用/不存在的方案一律当「待确认」（ok=false）。
// 调用方必须已加载方案缓存。
func userMasterPlanID(userID int) (int, bool) {
	if userID <= 0 {
		return 0, false
	}
	bindings, ok := userAccessPlanCache.Get(userID)
	if !ok || len(bindings) == 0 {
		return 0, false
	}
	master := 0
	for _, binding := range bindings {
		if !binding.IsDefault {
			continue
		}
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok || !plan.Enabled || master != 0 {
			return 0, false
		}
		master = binding.AccessPlanID
	}
	return master, master != 0
}

func accessPlanDefaultForUser(userID int, ctx context.Context) (*model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	if userID > 0 {
		// 主档只认唯一默认标记：绑定集里「ID 最小」或「站点默认」都不算这个人的档。
		// 没有确认的主档（未指派 / 待确认）就返回 nil，由调用方按「无档」处理。
		master, ok := userMasterPlanID(userID)
		if !ok {
			return nil, nil
		}
		if plan, ok := accessPlanCache.Get(master); ok && plan.Enabled {
			return copyAccessPlan(plan), nil
		}
		return nil, nil
	}
	return accessPlanDefault(ctx)
}

func userAllowedAccessPlanIDSet(userID int, ctx context.Context) (map[int]struct{}, bool, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, false, err
	}
	if userID <= 0 {
		return nil, false, nil
	}
	bindings, ok := userAccessPlanCache.Get(userID)
	if !ok {
		return nil, false, nil
	}
	allowed := make(map[int]struct{}, len(bindings))
	for _, binding := range enabledUserBindings(bindings) {
		allowed[binding.AccessPlanID] = struct{}{}
	}
	return allowed, true, nil
}

func attachUserAccessPlans(user *model.User) {
	if user == nil || user.ID <= 0 {
		return
	}
	bindings, ok := userAccessPlanCache.Get(user.ID)
	if !ok || len(bindings) == 0 {
		return
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].IsDefault != bindings[j].IsDefault {
			return bindings[i].IsDefault
		}
		return bindings[i].AccessPlanID < bindings[j].AccessPlanID
	})
	user.AccessPlanIDs = make([]int, 0, len(bindings))
	user.AccessPlans = make([]model.AccessPlan, 0, len(bindings))
	user.DefaultAccessPlanID = 0
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok {
			continue
		}
		user.AccessPlanIDs = append(user.AccessPlanIDs, binding.AccessPlanID)
		user.AccessPlans = append(user.AccessPlans, plan)
		if binding.IsDefault {
			user.DefaultAccessPlanID = binding.AccessPlanID
		}
	}
}

func enabledUserBindings(bindings []model.UserAccessPlan) []model.UserAccessPlan {
	if len(bindings) == 0 {
		return nil
	}
	result := make([]model.UserAccessPlan, 0, len(bindings))
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok || !plan.Enabled {
			continue
		}
		result = append(result, binding)
	}
	return result
}
