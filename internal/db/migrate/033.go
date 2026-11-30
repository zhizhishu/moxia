package migrate

import (
	"fmt"
	"sort"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 33,
		Up:      migrateUserTierMasterPlans,
	})
}

// migrateUserTierMasterPlans 给存量用户归类出「主档」（用户档位第 1 笔）。
//
// 表达方式只有两处，一次事务里一起写：
//   - user_access_plans.is_default：唯一主档标记（0 条 = 主档待确认）；
//   - users.default_access_plan_id：同一件事的落库冗余列（列本身由 AutoMigrate 加，见
//     model.User.DefaultAccessPlanID），0 = 没有确认的主档。
//
// 推断输入**只有用户已有授权**（user_access_plans）。绝不按价格、ID 顺序、站点默认或
// 历史「全档身份」给任何人补授权：这条迁移一行绑定都不新增、不删除，只改 is_default 标记
// 与主档列。旧 Key 的补默认（migrate/004.go）是站点默认口径，不能拿来当用户授权证据。
//
// 归类口径（与任务书 §1.1 的表一致）：
//
//	仅一个启用档，且没有冲突默认        → 确认为主档
//	多个启用档，恰好一个有效默认        → 该默认就是主档（其余绑定留着给管理员逐项重授）
//	多个默认 / 无有效默认但多启用档 /
//	唯一启用档但对不上有效默认（失效默认）→ 待确认：清掉歧义默认，保留原绑定
//	无绑定 / 全停用 / 方案不存在         → 待确认：保留可调查的绑定（若有）
//
// 幂等：归类只看绑定本身，不依赖上一次的标记值；跑到第二次结果完全相同。
// 待确认用户的候选 ID 在日志里逐条列出（原始绑定行一条都没删，后台可随时核对/确认）。
func migrateUserTierMasterPlans(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	m := db.Migrator()
	if !m.HasTable(&model.User{}) || !m.HasTable(&model.UserAccessPlan{}) {
		return nil
	}

	var bindings []model.UserAccessPlan
	if err := db.Find(&bindings).Error; err != nil {
		return fmt.Errorf("load user access plans: %w", err)
	}

	// 方案不存在或已停用的绑定不能当主档：它们仍然保留（供后台核对），但不是授权。
	enabledPlans := make(map[int]bool)
	if m.HasTable(&model.AccessPlan{}) {
		var plans []model.AccessPlan
		if err := db.Select("id", "enabled").Find(&plans).Error; err != nil {
			return fmt.Errorf("load access plans: %w", err)
		}
		for _, plan := range plans {
			enabledPlans[plan.ID] = plan.Enabled
		}
	}

	byUser := make(map[int][]model.UserAccessPlan, len(bindings))
	for _, binding := range bindings {
		byUser[binding.UserID] = append(byUser[binding.UserID], binding)
	}
	userIDs := make([]int, 0, len(byUser))
	for userID := range byUser {
		userIDs = append(userIDs, userID)
	}
	sort.Ints(userIDs)

	storedMasters := make(map[int]int, len(userIDs))
	if len(userIDs) > 0 {
		type userMasterRow struct {
			ID                  int
			DefaultAccessPlanID int
		}
		var rows []userMasterRow
		if err := db.Table("users").Select("id", "default_access_plan_id").Where("id IN ?", userIDs).Find(&rows).Error; err != nil {
			return fmt.Errorf("load user master plans: %w", err)
		}
		for _, row := range rows {
			storedMasters[row.ID] = row.DefaultAccessPlanID
		}
	}

	type pendingUser struct {
		userID     int
		candidates []int
	}
	confirmed := 0
	pending := make([]pendingUser, 0)

	if err := db.Transaction(func(tx *gorm.DB) error {
		for _, userID := range userIDs {
			master, candidates := classifyUserTierMaster(byUser[userID], enabledPlans)
			// 「已经收敛」必须两个表达同时成立：主档列与归类一致，且绑定上的默认标记也已经
			// 就是归类结果。只比主档列不够 —— 歧义用户的这一列本来就可能是 0（历史行没写过
			// 这列），而绑定上还留着两个默认标记，那样会漏掉「清歧义默认」这一步，
			// 待确认用户带着多主档标记上线。
			if storedMasters[userID] == master && hasUserTierDefault(tx, userID, master) {
				if master == 0 {
					pending = append(pending, pendingUser{userID: userID, candidates: candidates})
				} else {
					confirmed++
				}
				continue
			}
			if err := clearUserTierDefaults(tx, userID); err != nil {
				return err
			}
			if master != 0 {
				if err := tx.Model(&model.UserAccessPlan{}).
					Where("user_id = ? AND access_plan_id = ?", userID, master).
					UpdateColumn("is_default", true).Error; err != nil {
					return fmt.Errorf("set user %d master plan %d: %w", userID, master, err)
				}
			}
			// 迁移不是用户动作：用 Table（无钩子、不动 updated_at）只写这一列。
			if err := tx.Table("users").Where("id = ?", userID).
				UpdateColumn("default_access_plan_id", master).Error; err != nil {
				return fmt.Errorf("set user %d default_access_plan_id %d: %w", userID, master, err)
			}
			if master == 0 {
				pending = append(pending, pendingUser{userID: userID, candidates: candidates})
			} else {
				confirmed++
			}
		}
		return nil
	}); err != nil {
		return err
	}

	log.Infof("migration 033: %d user(s) confirmed master plan, %d user(s) pending confirmation (bindings preserved)", confirmed, len(pending))
	for _, item := range pending {
		log.Warnf("migration 033: user %d master plan needs confirmation; candidate plan ids %v (existing bindings kept, no default marker)", item.userID, item.candidates)
	}
	return nil
}

// classifyUserTierMaster 按用户已有绑定给出（主档 ID, 候选 ID 列表）。0 = 主档待确认。
func classifyUserTierMaster(bindings []model.UserAccessPlan, enabledPlans map[int]bool) (int, []int) {
	enabledIDs := make([]int, 0, len(bindings))
	defaults := make([]int, 0, 1)
	hasInvalidDefault := false
	for _, binding := range bindings {
		if !enabledPlans[binding.AccessPlanID] {
			// 方案不存在或已停用：保留绑定，但不能当主档；它若是默认，就是一个失效默认。
			if binding.IsDefault {
				hasInvalidDefault = true
			}
			continue
		}
		enabledIDs = append(enabledIDs, binding.AccessPlanID)
		if binding.IsDefault {
			defaults = append(defaults, binding.AccessPlanID)
		}
	}
	sort.Ints(enabledIDs)
	switch {
	case hasInvalidDefault:
		// 唯一启用档但另有有效之外的默认、或默认指向失效方案：歧义，交给人确认。
		return 0, enabledIDs
	case len(defaults) > 1:
		return 0, enabledIDs
	case len(defaults) == 1:
		return defaults[0], nil
	case len(enabledIDs) == 1:
		return enabledIDs[0], nil
	default:
		return 0, enabledIDs
	}
}

// hasUserTierDefault 报告该用户当前的默认标记是否已经收敛到 want：
// want > 0 → 恰好那一行带标记；want == 0 → 一行带标记都没有。
func hasUserTierDefault(tx *gorm.DB, userID, want int) bool {
	var rows []model.UserAccessPlan
	if err := tx.Where("user_id = ? AND is_default = ?", userID, true).Find(&rows).Error; err != nil {
		return false
	}
	if want == 0 {
		return len(rows) == 0
	}
	return len(rows) == 1 && rows[0].AccessPlanID == want
}

func clearUserTierDefaults(tx *gorm.DB, userID int) error {
	if err := tx.Model(&model.UserAccessPlan{}).
		Where("user_id = ? AND is_default = ?", userID, true).
		UpdateColumn("is_default", false).Error; err != nil {
		return fmt.Errorf("clear user %d default markers: %w", userID, err)
	}
	return nil
}
