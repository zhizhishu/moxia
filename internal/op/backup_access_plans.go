package op

import (
	"fmt"
	"sort"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 备份 v3 的方案 / 路由 / 计费 / 绑定段（见 model.DBDump 的九个数组）。
//
// 语义与备份里其它表一致：**增量**，一行都不删 —— 按主键 upsert，本地独有的方案、绑定与
// 本地改过的其它行都留着。
//   - 版本 < 3 或九个数组一个都没有 → 这几张表一行都不动。于是 v1/v2 备份，以及手写/残缺的
//     v3 备份（意外带着新键）都不可能清掉存量方案与 vip/svip/ssvip 默认种子。
//   - 顺序照外键：profiles → rules / billing rules / plans → targets / membership / bindings。
//     users、api_keys 由调用方在同一事务里先导，否则绑定会指向还不存在的行。合法备份按这个
//     顺序写就不会撞外键，不必再回扫全库的父 ID。
//   - SQLite 这边外键是关的（internal/db/db.go 的 initSQLite 注释），顺序是为了
//     MySQL / PostgreSQL —— 它们真的会校验。

// dbDumpHasAccessPlanSection 报告备份是否携带方案段。JSON 用 omitempty，没有行就没有键，
// 所以 nil 与「空数组」在这里都表示「备份没带这一段」。
func dbDumpHasAccessPlanSection(dump *model.DBDump) bool {
	return dump.AccessRouteProfiles != nil ||
		dump.AccessRouteRules != nil ||
		dump.AccessRouteTargets != nil ||
		dump.AccessBillingProfiles != nil ||
		dump.AccessBillingModelRules != nil ||
		dump.AccessPlans != nil ||
		dump.AccessPlanChannels != nil ||
		dump.UserAccessPlans != nil ||
		dump.APIKeyAccessPlans != nil
}

// exportAccessPlanTables 只读九张表本身，不 Preload 关联：嵌套的 rules / targets /
// model_rules / route_profile 落进 JSON 会被当成「顺手重建子行」，与增量语义冲突。
func exportAccessPlanTables(conn *gorm.DB, d *model.DBDump) error {
	if err := conn.Find(&d.AccessRouteProfiles).Error; err != nil {
		return fmt.Errorf("export access_route_profiles: %w", err)
	}
	if err := conn.Find(&d.AccessRouteRules).Error; err != nil {
		return fmt.Errorf("export access_route_rules: %w", err)
	}
	if err := conn.Find(&d.AccessRouteTargets).Error; err != nil {
		return fmt.Errorf("export access_route_targets: %w", err)
	}
	if err := conn.Find(&d.AccessBillingProfiles).Error; err != nil {
		return fmt.Errorf("export access_billing_profiles: %w", err)
	}
	if err := conn.Find(&d.AccessBillingModelRules).Error; err != nil {
		return fmt.Errorf("export access_billing_model_rules: %w", err)
	}
	if err := conn.Find(&d.AccessPlans).Error; err != nil {
		return fmt.Errorf("export access_plans: %w", err)
	}
	if err := conn.Find(&d.AccessPlanChannels).Error; err != nil {
		return fmt.Errorf("export access_plan_channels: %w", err)
	}
	if err := conn.Find(&d.UserAccessPlans).Error; err != nil {
		return fmt.Errorf("export user_access_plans: %w", err)
	}
	if err := conn.Find(&d.APIKeyAccessPlans).Error; err != nil {
		return fmt.Errorf("export api_key_access_plans: %w", err)
	}
	return nil
}

// importAccessPlanTables 在调用方的事务里按「父 → 子 → 绑定」写方案段。
func importAccessPlanTables(tx *gorm.DB, dump *model.DBDump, res *model.DBImportResult, preExistingChannels map[int]struct{}) error {
	if dump.Version < 3 || !dbDumpHasAccessPlanSection(dump) {
		return nil
	}
	// Read old ownership before any upsert can move a relationship from channel A
	// to channel B, then lock plans -> profiles -> channels in the shared order.
	// If the scope expands while locking, the attempt is rolled back and retried
	// from scratch rather than locking new plans after already-held channels.
	scope, err := lockImportedAccessPlanScopeStableQ3(tx, dump)
	if err != nil {
		return err
	}
	oldOwnershipChannels := scope.channelList()
	if err := upsertImportedAccessRows(tx, res, &model.AccessRouteProfile{}, "access_route_profiles",
		dump.AccessRouteProfiles, nil, nil); err != nil {
		return err
	}
	if err := upsertImportedAccessRows(tx, res, &model.AccessBillingProfile{}, "access_billing_profiles",
		dump.AccessBillingProfiles, nil, nil); err != nil {
		return err
	}
	if err := upsertImportedAccessRows(tx, res, &model.AccessRouteRule{}, "access_route_rules",
		dump.AccessRouteRules, normalizeImportedRouteRulePrompt, nil); err != nil {
		return err
	}
	if err := upsertImportedAccessRows(tx, res, &model.AccessBillingModelRule{}, "access_billing_model_rules",
		dump.AccessBillingModelRules, nil, disabledBillingRuleIDs); err != nil {
		return err
	}
	if err := upsertImportedAccessRows(tx, res, &model.AccessPlan{}, "access_plans",
		dump.AccessPlans, normalizeImportedPlanPrompt, disabledAccessPlanIDs); err != nil {
		return err
	}
	if err := validateImportedAccessPlanParentsQ3(tx, dump); err != nil {
		return err
	}
	if err := upsertImportedAccessRows(tx, res, &model.AccessRouteTarget{}, "access_route_targets",
		dump.AccessRouteTargets, nil, disabledRouteTargetIDs); err != nil {
		return err
	}
	if err := upsertImportedAccessRows(tx, res, &model.AccessPlanChannel{}, "access_plan_channels",
		dump.AccessPlanChannels, nil, nil); err != nil {
		return err
	}
	if err := upsertImportedAccessRows(tx, res, &model.UserAccessPlan{}, "user_access_plans",
		dump.UserAccessPlans, nil, nil); err != nil {
		return err
	}
	if err := upsertImportedAccessRows(tx, res, &model.APIKeyAccessPlan{}, "api_key_access_plans",
		dump.APIKeyAccessPlans, nil, nil); err != nil {
		return err
	}
	if err := syncImportedUserMasters(tx, dump.UserAccessPlans); err != nil {
		return err
	}
	return bumpImportedAccessPlanChannelRevisionsQ2(tx, dump, preExistingChannels, oldOwnershipChannels)
}

// bumpImportedAccessPlanChannelRevisions advances the local ConfigRevision of
// already-existing channels whose membership or route targets this incremental
// backup import touched. Newly imported channels keep their fresh local 1/1
// version; existing channels must not keep a stale editor revision across an
// import that changed their access-plan graph.
func bumpImportedAccessPlanChannelRevisions(tx *gorm.DB, dump *model.DBDump, preExistingChannels map[int]struct{}) error {
	return bumpImportedAccessPlanChannelRevisionsQ2(tx, dump, preExistingChannels, nil)
}

func bumpImportedAccessPlanChannelRevisionsQ2(tx *gorm.DB, dump *model.DBDump, preExistingChannels map[int]struct{}, oldOwnershipChannels []int) error {
	if !tx.Migrator().HasTable(&model.Channel{}) {
		return nil
	}
	// Channels newly created by this import keep their fresh local 1/1 version.
	// Every other touched channel pre-existed locally (including ownership rows
	// discovered only after the locks were acquired) and must advance revision.
	newlyImported := make(map[int]struct{})
	for _, row := range dump.Channels {
		if row.ID > 0 {
			if _, existed := preExistingChannels[row.ID]; !existed {
				newlyImported[row.ID] = struct{}{}
			}
		}
	}
	for _, row := range dump.ChannelKeys {
		if row.ChannelID > 0 {
			if _, existed := preExistingChannels[row.ChannelID]; !existed {
				newlyImported[row.ChannelID] = struct{}{}
			}
		}
	}
	affected := make(map[int]struct{})
	add := func(id int) {
		if id <= 0 {
			return
		}
		if _, isNew := newlyImported[id]; isNew {
			return
		}
		affected[id] = struct{}{}
	}
	for _, id := range oldOwnershipChannels {
		add(id)
	}
	for _, row := range dump.AccessPlanChannels {
		add(row.ChannelID)
	}
	for _, row := range dump.AccessRouteTargets {
		add(row.ChannelID)
	}
	if len(dump.AccessPlans) > 0 {
		planIDs := make([]int, 0, len(dump.AccessPlans))
		for _, plan := range dump.AccessPlans {
			if plan.ID > 0 {
				planIDs = append(planIDs, plan.ID)
			}
		}
		if len(planIDs) > 0 && tx.Migrator().HasTable(&model.AccessPlanChannel{}) {
			var memberChannels []int
			if err := tx.Model(&model.AccessPlanChannel{}).
				Where("plan_id IN ?", planIDs).
				Distinct().Pluck("channel_id", &memberChannels).Error; err != nil {
				return fmt.Errorf("load imported plan member channels: %w", err)
			}
			for _, id := range memberChannels {
				add(id)
			}
		}
	}
	if len(affected) == 0 {
		return nil
	}
	ids := make([]int, 0, len(affected))
	for id := range affected {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	_, err := bumpChannelRevisionsTx(tx, ids)
	return err
}

// upsertImportedAccessRows 按主键 upsert 一批行，并保证「停用位」落成 false。
//
// 三处 GORM 细节决定了这里的形状：
//   - Omit(clause.Associations)：dump 里嵌套的 rules / targets / model_rules 只当 JSON 字段，
//     绝不能因为带着就被顺手写库。
//   - 复制一份再改 normalize：提示词归一不回写调用方的 dump（同 prepareImportedChannels）。
//   - enabled 带 gorm:"default:true"：Create 把 false 当「没填」写成 true，OnConflict 的
//     excluded.enabled 同样是默认值。所以停用位必须在 upsert **之后**按 ID 显式写回，而 ID 要
//     在 upsert **之前**从原始行收集 —— Create 之后结构体已被回写成 true，那时再收集就空了。
func upsertImportedAccessRows[T any](tx *gorm.DB, res *model.DBImportResult, table any, label string,
	rows []T, normalize func(*T), disabled func(T) (int, bool)) error {
	if len(rows) == 0 {
		return nil
	}
	prepared := make([]T, len(rows))
	copy(prepared, rows)
	disabledIDs := make([]int, 0)
	for i := range prepared {
		if normalize != nil {
			normalize(&prepared[i])
		}
		if disabled != nil {
			if id, wantDisabled := disabled(prepared[i]); wantDisabled {
				disabledIDs = append(disabledIDs, id)
			}
		}
	}
	n, err := createUpsertAll(tx.Omit(clause.Associations), prepared, []clause.Column{{Name: "id"}})
	if err != nil {
		return fmt.Errorf("import %s: %w", label, err)
	}
	res.RowsAffected[label] = n
	if len(disabledIDs) > 0 {
		if err := persistDisabledAfterCreate(tx, table, disabledIDs); err != nil {
			return fmt.Errorf("persist disabled %s: %w", label, err)
		}
	}
	return nil
}

// disabledAccessPlanIDs / disabledBillingRuleIDs / disabledRouteTargetIDs 收集「本来要关着」
// 的行 ID，供 upsert 之后补写 enabled=false（enabled 带 default:true，见上面的注释）。
func disabledAccessPlanIDs(row model.AccessPlan) (int, bool) {
	return row.ID, !row.Enabled
}

func disabledBillingRuleIDs(row model.AccessBillingModelRule) (int, bool) {
	return row.ID, !row.Enabled
}

func disabledRouteTargetIDs(row model.AccessRouteTarget) (int, bool) {
	return row.ID, !row.Enabled
}

func normalizeImportedPlanPrompt(plan *model.AccessPlan) {
	// 与迁移 035 同一份纯函数：只换我们自己生成的提示词块边界，正文不动。
	plan.SystemPromptOverride = model.RewriteBrandPromptMarker(plan.SystemPromptOverride)
}

func normalizeImportedRouteRulePrompt(rule *model.AccessRouteRule) {
	rule.SystemPromptOverride = model.RewriteBrandPromptMarker(rule.SystemPromptOverride)
}

// syncImportedUserMasters 只同步这次导入 user binding 涉及的用户，判定口径是**落库后的全量
// 绑定**而不是 dump 里的局部子集：本地原本还有一条 default、dump 只带了一条非默认时，只看
// dump 会把一个仍然歧义的库写成「有主档」。
//
//	唯一 default → users.default_access_plan_id = 该方案（与 applyUserAccessPlanChangeTx 同口径）
//	一条 default 都没有 → 0（待确认）
//	多条 default → 不猜：明确报错，让管理员先解决这个歧义，而不是替他选一个或悄悄抹成 0。
func syncImportedUserMasters(tx *gorm.DB, bindings []model.UserAccessPlan) error {
	if len(bindings) == 0 {
		return nil
	}
	userIDs := make([]int, 0, len(bindings))
	seen := make(map[int]struct{}, len(bindings))
	for _, binding := range bindings {
		if _, ok := seen[binding.UserID]; ok {
			continue
		}
		seen[binding.UserID] = struct{}{}
		userIDs = append(userIDs, binding.UserID)
	}
	sort.Ints(userIDs)
	for _, userID := range userIDs {
		var defaults []model.UserAccessPlan
		if err := tx.Where("user_id = ? AND is_default = ?", userID, true).Find(&defaults).Error; err != nil {
			return fmt.Errorf("read user %d default access plan: %w", userID, err)
		}
		master := 0
		switch len(defaults) {
		case 0:
		case 1:
			master = defaults[0].AccessPlanID
		default:
			return fmt.Errorf("user %d has %d default access plans after import, cannot pick one", userID, len(defaults))
		}
		if err := tx.Table("users").Where("id = ?", userID).
			UpdateColumn("default_access_plan_id", master).Error; err != nil {
			return fmt.Errorf("sync user %d master plan: %w", userID, err)
		}
	}
	return nil
}
