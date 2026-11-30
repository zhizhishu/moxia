package op

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/db/migrate"
	"github.com/zhizhishu/octopus/internal/model"
)

func tierFixture(t *testing.T) (context.Context, model.AccessPlan, model.AccessPlan) {
	t.Helper()
	ctx := setupAccessPlanTest(t)
	if err := UserInit(); err != nil {
		t.Fatalf("initialize users: %v", err)
	}
	if err := apiKeyRefreshCache(ctx); err != nil {
		t.Fatalf("initialize API keys: %v", err)
	}
	plans, err := AccessPlanList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bySlug := make(map[string]model.AccessPlan, len(plans))
	for _, plan := range plans {
		bySlug[plan.Slug] = plan
	}
	vip, svip := bySlug["vip"], bySlug["svip"]
	if vip.ID == 0 || svip.ID == 0 || !vip.Enabled || !svip.Enabled {
		t.Fatal("fixture requires enabled VIP and SVIP")
	}
	return ctx, vip, svip
}

func tierUser(t *testing.T, ctx context.Context, planID int) model.User {
	t.Helper()
	user, err := UserCreate(model.UserCreateRequest{
		Username: "tier-fixture-owner", Password: "test-password-123", Role: model.UserRoleUser,
		Status: model.UserStatusActive, AccessPlanIDs: []int{planID}, DefaultAccessPlanID: planID,
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func TestTierSelectionDoesNotCreateKeyBindings(t *testing.T) {
	ctx, vip, _ := tierFixture(t)
	user := tierUser(t, ctx, vip.ID)
	// Represent an empty legacy binding after a manual import. The selector is a read path.
	key := model.APIKey{Name: "tier fixture", APIKey: "sk-octopus-tier-empty", Enabled: true, UserID: user.ID}
	if err := db.GetDB().WithContext(ctx).Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	if err := apiKeyRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	_, _ = AccessPlanSelect(key.ID, "", ctx)
	var rows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.APIKeyAccessPlan{}).Where("api_key_id = ?", key.ID).Count(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("selection inserted %d key bindings, want 0", rows)
	}
}

func TestTierDefaultKeyFollowsUserDowngrade(t *testing.T) {
	ctx, vip, svip := tierFixture(t)
	user := tierUser(t, ctx, svip.ID)
	key := model.APIKey{UserID: user.ID, Name: "tier fixture", APIKey: "sk-octopus-tier-follow", Enabled: true}
	if err := APIKeyCreate(&key, ctx); err != nil {
		t.Fatal(err)
	}
	readStored := func() []model.APIKeyAccessPlan {
		t.Helper()
		var rows []model.APIKeyAccessPlan
		if err := db.GetDB().WithContext(ctx).Where("api_key_id = ?", key.ID).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if rows := readStored(); len(rows) != 1 || rows[0].AccessPlanID != svip.ID || !rows[0].IsDefault {
		t.Fatalf("fixture's initial key binding = %+v, want only default SVIP", rows)
	}
	if err := UserAccessPlanSet(user.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("downgrade: %v", err)
	}
	if rows := readStored(); len(rows) != 1 || rows[0].AccessPlanID != vip.ID || !rows[0].IsDefault {
		t.Errorf("stored following key binding after downgrade = %+v, want only default VIP (%d)", rows, vip.ID)
	}
}

func TestTierUnassignedRegistrationHasNoPlan(t *testing.T) {
	ctx, _, _ := tierFixture(t)
	if err := SettingSetString(model.SettingKeyUserRegistrationEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	user, err := UserRegister(model.UserRegister{
		Username: "tier-unassigned-fixture", Password: "test-password-123",
	}, "192.0.2.20", ctx)
	if err != nil {
		t.Fatalf("registration: %v", err)
	}
	if _, err := UserVerify(user.Username, "test-password-123"); err != nil {
		t.Fatalf("unassigned user cannot sign in: %v", err)
	}
	var rows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.UserAccessPlan{}).Where("user_id = ?", user.ID).Count(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if rows != 0 || user.DefaultAccessPlanID != 0 {
		t.Errorf("unassigned registration received %d plan bindings and default %d, want none", rows, user.DefaultAccessPlanID)
	}
}

// 未显式授权 ≠ 档位硬边界：管理员创建时一张档都没点的用户是「未指派」，不该凭空
// 多出一条「站点默认档」的绑定；他的 Key 建出来也不能「跟随」出一个没人授予过的主档。
//
// 为什么钉在写入端而不是选路端：绑定一旦落库，op.AccessPlanExplicitlyHeldByKey 就只能
// 报「显式持有」，选路据此把一张还一条成员都没配的档当硬边界（档内没有这个模型 404、
// 失败也永不回落模型池）—— MCP / hlwy 这类按普通用户请求走的内部调用方，以及所有
// 未显式授权的存量请求会被整体打成 404。
func TestTierCreateWithoutPlanStaysUnassigned(t *testing.T) {
	ctx, _, _ := tierFixture(t)
	user, err := UserCreate(model.UserCreateRequest{
		Username: "tier-unassigned-create", Password: "test-password-123",
		Role: model.UserRoleUser, Status: model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user without plan input: %v", err)
	}
	var userRows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.UserAccessPlan{}).Where("user_id = ?", user.ID).Count(&userRows).Error; err != nil {
		t.Fatal(err)
	}
	if userRows != 0 || user.DefaultAccessPlanID != 0 {
		t.Errorf("admin-created user without plan input received %d plan bindings and default %d, want none", userRows, user.DefaultAccessPlanID)
	}
	key := model.APIKey{UserID: user.ID, Name: "tier unassigned key", APIKey: "sk-octopus-tier-unassigned-create", Enabled: true}
	if err := APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create key: %v", err)
	}
	var keyRows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.APIKeyAccessPlan{}).Where("api_key_id = ?", key.ID).Count(&keyRows).Error; err != nil {
		t.Fatal(err)
	}
	if keyRows != 0 {
		t.Errorf("key of an unassigned user received %d plan bindings, want none", keyRows)
	}
	// 选路仍然能取到一张「推导出来的档」（站点默认），但它不是显式持有：那个分支必须回落到模型池。
	plan, err := AccessPlanSelectStrict(key.ID, "", ctx)
	if err != nil {
		t.Fatalf("select plan for unassigned key: %v", err)
	}
	if plan == nil {
		return
	}
	held, err := AccessPlanExplicitlyHeldByKey(key.ID, plan.ID, ctx)
	if err != nil {
		t.Fatalf("check explicitly held plan: %v", err)
	}
	if held {
		t.Errorf("an unassigned key is treated as explicitly holding plan %q: the tier boundary would 404 every model outside it", plan.Slug)
	}
}

func TestTierOwnerAndDowngradeAreAtomic(t *testing.T) {
	t.Run("InvalidPlanLeavesUserUnchanged", testTierInvalidPlanLeavesUserUnchanged)
	t.Run("KeyBindingWriteFailureRollsBackDowngrade", testTierKeyBindingWriteFailureRollsBackDowngrade)
}

func testTierInvalidPlanLeavesUserUnchanged(t *testing.T) {
	ctx, vip, _ := tierFixture(t)
	user := tierUser(t, ctx, vip.ID)
	newName := "tier-fixture-renamed"
	missingPlan := 1_000_000
	plans := []int{missingPlan}
	_, err := UserPatch(model.UserPatchRequest{
		ID: user.ID, Username: &newName, AccessPlanIDs: &plans, DefaultAccessPlanID: &missingPlan,
	}, user.ID, ctx)
	if err == nil {
		t.Fatal("user update with missing plan was accepted")
	}
	var stored model.User
	if err := db.GetDB().WithContext(ctx).First(&stored, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Username != user.Username {
		t.Errorf("rejected plan update persisted username %q, want %q", stored.Username, user.Username)
	}
}

func testTierKeyBindingWriteFailureRollsBackDowngrade(t *testing.T) {
	ctx, vip, svip := tierFixture(t)
	user := tierUser(t, ctx, svip.ID)
	key := model.APIKey{UserID: user.ID, Name: "tier fixture", APIKey: "sk-octopus-tier-atomic", Enabled: true}
	if err := APIKeyCreate(&key, ctx); err != nil {
		t.Fatal(err)
	}
	gormDB := db.GetDB().WithContext(ctx)
	if err := gormDB.Exec(`CREATE TRIGGER tier_reject_binding_insert BEFORE INSERT ON api_key_access_plans
		BEGIN SELECT RAISE(ABORT, 'forced tier binding write failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if err := gormDB.Exec(`CREATE TRIGGER tier_reject_binding_update BEFORE UPDATE ON api_key_access_plans
		BEGIN SELECT RAISE(ABORT, 'forced tier binding write failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	status := model.UserStatusDisabled
	planIDs := []int{vip.ID}
	_, err := UserPatch(model.UserPatchRequest{
		ID: user.ID, Status: &status, AccessPlanIDs: &planIDs, DefaultAccessPlanID: &vip.ID,
	}, user.ID, ctx)
	if err == nil {
		t.Fatal("downgrade succeeded despite key binding write failure")
	}
	var storedUser model.User
	var storedUserBindings []model.UserAccessPlan
	var storedKeyBindings []model.APIKeyAccessPlan
	if err := gormDB.First(&storedUser, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := gormDB.Where("user_id = ?", user.ID).Find(&storedUserBindings).Error; err != nil {
		t.Fatal(err)
	}
	if err := gormDB.Where("api_key_id = ?", key.ID).Find(&storedKeyBindings).Error; err != nil {
		t.Fatal(err)
	}
	if storedUser.Status != user.Status ||
		len(storedUserBindings) != 1 || storedUserBindings[0].AccessPlanID != svip.ID || !storedUserBindings[0].IsDefault ||
		len(storedKeyBindings) != 1 || storedKeyBindings[0].AccessPlanID != svip.ID || !storedKeyBindings[0].IsDefault {
		t.Errorf("downgrade partially committed: status=%s user bindings=%+v key bindings=%+v",
			storedUser.Status, storedUserBindings, storedKeyBindings)
	}
}

func TestTierMigrationMarksAmbiguousUsers(t *testing.T) {
	const upgradeDBEnv = "OCTOPUS_TIER_TEST_UPGRADE_DB"
	if path := os.Getenv(upgradeDBEnv); path != "" {
		if err := db.InitDB("sqlite", path, false); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "octopus.db")
	runStartup := func() {
		t.Helper()
		child := exec.Command(os.Args[0], "-test.run=^TestTierMigrationMarksAmbiguousUsers$")
		child.Env = append(os.Environ(), upgradeDBEnv+"="+path)
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("startup failed: %v\n%s", err, output)
		}
	}
	runStartup()
	if err := db.InitDB("sqlite", path, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := accessPlanEnsureSeedDefaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	store := db.GetDB()
	var vip, svip model.AccessPlan
	if err := store.Where("slug = ?", "vip").First(&vip).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.Where("slug = ?", "svip").First(&svip).Error; err != nil {
		t.Fatal(err)
	}
	ambiguous := model.User{Username: "tier-legacy-ambiguous", Role: model.UserRoleUser, Status: model.UserStatusActive}
	clear := model.User{Username: "tier-legacy-clear", Role: model.UserRoleUser, Status: model.UserStatusActive}
	for _, user := range []*model.User{&ambiguous, &clear} {
		if err := store.Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	bindings := []model.UserAccessPlan{
		{UserID: ambiguous.ID, AccessPlanID: vip.ID, IsDefault: true},
		{UserID: ambiguous.ID, AccessPlanID: svip.ID, IsDefault: true},
		{UserID: clear.ID, AccessPlanID: vip.ID},
	}
	if err := store.Create(&bindings).Error; err != nil {
		t.Fatal(err)
	}
	// Model a snapshot upgraded through the final migration on b46d2429.
	// A fresh process runs the production migration registration and startup.
	const lastBaselineMigration = 32
	if err := store.Where("version > ?", lastBaselineMigration).Delete(&migrate.MigrationRecord{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	runStartup()
	// Inspect the child process's committed state without running startup again.
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rows, err := conn.QueryContext(t.Context(), "SELECT user_id, access_plan_id FROM user_access_plans WHERE user_id IN (?, ?) AND is_default = TRUE", ambiguous.ID, clear.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	defaults := map[int][]int{}
	for rows.Next() {
		var userID, planID int
		if err := rows.Scan(&userID, &planID); err != nil {
			t.Fatal(err)
		}
		defaults[userID] = append(defaults[userID], planID)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(defaults[ambiguous.ID]) != 0 {
		t.Errorf("ambiguous user still has default markers %v, want pending confirmation", defaults[ambiguous.ID])
	}
	if got := defaults[clear.ID]; len(got) != 1 || got[0] != vip.ID {
		t.Errorf("clear legacy user has defaults %v, want [%d]", got, vip.ID)
	}
}

func TestTierSyncNeverAddsForeignChannels(t *testing.T) {
	ctx, _, svip := tierFixture(t)
	const modelName = "tier-sync-fixture-model"
	rule := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: modelName}
	if err := AccessRouteRuleCreate(&rule, ctx); err != nil {
		t.Fatal(err)
	}
	channel := model.Channel{Name: "tier fixture unassigned channel", Enabled: true, Model: modelName}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatal(err)
	}
	var rows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteTarget{}).
		Where("route_rule_id = ? AND channel_id = ?", rule.ID, channel.ID).Count(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("sync created %d target rows for a channel with no explicit membership, want 0", rows)
	}
}
