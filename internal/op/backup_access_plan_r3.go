package op

import (
	"fmt"
	"sort"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

const maxImportedAccessScopeAttemptsQ3 = 8

// Test-only hooks; nil in production.
var importedAccessScopeLockHook func(planIDs, profileIDs, channelIDs []int)
var importedAccessScopeAfterLockHook func(attempt int, scope importedAccessScopeQ2)
var importedAccessScopeRetryHook func(attempt int)

// lockImportedAccessPlanScopeStableQ3 locks plans -> profiles -> channels in the
// canonical total order. If a concurrent writer changes the touched ownership
// graph while we acquire locks, the collected scope grows; instead of locking the
// newly discovered plans/profiles after channels (a lock-order inversion), the
// attempt is rolled back to its savepoint (releasing its locks on PostgreSQL) and
// retried with the expanded scope locked from scratch in canonical order.
func lockImportedAccessPlanScopeStableQ3(tx *gorm.DB, dump *model.DBDump) (importedAccessScopeQ2, error) {
	for attempt := 0; attempt < maxImportedAccessScopeAttemptsQ3; attempt++ {
		savepoint := fmt.Sprintf("moxia_import_access_scope_%d", attempt)
		if err := tx.SavePoint(savepoint).Error; err != nil {
			return importedAccessScopeQ2{}, err
		}
		preScope, err := collectImportedAccessScopeQ2(tx, dump)
		if err != nil {
			return importedAccessScopeQ2{}, err
		}
		if importedAccessScopeLockHook != nil {
			importedAccessScopeLockHook(preScope.planList(), preScope.profileList(), preScope.channelList())
		}
		if err := lockImportedAccessScopeQ2(tx, preScope); err != nil {
			return importedAccessScopeQ2{}, err
		}
		if importedAccessScopeAfterLockHook != nil {
			importedAccessScopeAfterLockHook(attempt, preScope)
		}
		lockedScope, err := collectImportedAccessScopeQ2(tx, dump)
		if err != nil {
			return importedAccessScopeQ2{}, err
		}
		if importedAccessScopeSubsetQ3(lockedScope, preScope) {
			if err := tx.Exec("RELEASE SAVEPOINT " + savepoint).Error; err != nil {
				return importedAccessScopeQ2{}, err
			}
			return mergeImportedAccessScopesQ3(preScope, lockedScope), nil
		}
		if err := tx.RollbackTo(savepoint).Error; err != nil {
			return importedAccessScopeQ2{}, err
		}
		if importedAccessScopeRetryHook != nil {
			importedAccessScopeRetryHook(attempt)
		}
		if err := tx.Exec("RELEASE SAVEPOINT " + savepoint).Error; err != nil {
			return importedAccessScopeQ2{}, err
		}
	}
	return importedAccessScopeQ2{}, fmt.Errorf("import access plan scope kept changing during locking")
}

func importedAccessScopeSubsetQ3(sub, super importedAccessScopeQ2) bool {
	for id := range sub.planIDs {
		if _, ok := super.planIDs[id]; !ok {
			return false
		}
	}
	for id := range sub.profileIDs {
		if _, ok := super.profileIDs[id]; !ok {
			return false
		}
	}
	for id := range sub.channelIDs {
		if _, ok := super.channelIDs[id]; !ok {
			return false
		}
	}
	return true
}

func mergeImportedAccessScopesQ3(a, b importedAccessScopeQ2) importedAccessScopeQ2 {
	out := newImportedAccessScopeQ2()
	for id := range a.planIDs {
		out.addPlan(id)
	}
	for id := range b.planIDs {
		out.addPlan(id)
	}
	for id := range a.profileIDs {
		out.addProfile(id)
	}
	for id := range b.profileIDs {
		out.addProfile(id)
	}
	for id := range a.channelIDs {
		out.addChannel(id)
	}
	for id := range b.channelIDs {
		out.addChannel(id)
	}
	return out
}

// validateImportedAccessPlanParentsQ3 rejects dangling membership/binding rows
// whose parent access plan does not exist after the plan upserts. Without this
// check the lock query's Find silently returns fewer rows and the child upsert
// persists a row pointing at a deleted/missing plan.
func validateImportedAccessPlanParentsQ3(tx *gorm.DB, dump *model.DBDump) error {
	refs := make(map[int]string)
	add := func(id int, source string) {
		if id <= 0 {
			return
		}
		if _, exists := refs[id]; !exists {
			refs[id] = source
		}
	}
	for _, row := range dump.AccessPlanChannels {
		add(row.PlanID, "access_plan_channels")
	}
	for _, row := range dump.UserAccessPlans {
		add(row.AccessPlanID, "user_access_plans")
	}
	for _, row := range dump.APIKeyAccessPlans {
		add(row.AccessPlanID, "api_key_access_plans")
	}
	if len(refs) == 0 {
		return nil
	}
	if !tx.Migrator().HasTable(&model.AccessPlan{}) {
		return fmt.Errorf("import access plan children: access_plans table missing")
	}
	ids := make([]int, 0, len(refs))
	for id := range refs {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var found []int
	if err := tx.Model(&model.AccessPlan{}).Where("id IN ?", ids).Pluck("id", &found).Error; err != nil {
		return fmt.Errorf("load imported parent access plans: %w", err)
	}
	have := make(map[int]struct{}, len(found))
	for _, id := range found {
		have[id] = struct{}{}
	}
	for _, id := range ids {
		if _, ok := have[id]; !ok {
			return fmt.Errorf("import %s: parent access plan %d not found", refs[id], id)
		}
	}
	return nil
}
