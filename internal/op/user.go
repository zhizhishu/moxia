package op

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/cache"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
)

var userCache = cache.New[int, model.User](8)
var userNameIDMap = cache.New[string, int](8)

// userRelayIPSaveTimeout 是一轮 relay IP 审计批量落库的超时。
const userRelayIPSaveTimeout = 30 * time.Second

// userRelayIPRecord 是一条待落库的 relay IP 审计(同一用户只留最后一次)。
type userRelayIPRecord struct {
	ip      string
	relayAt int64
}

// userRelayIPPending 暂存待落库的 relay IP 审计。last_relay_ip/at 是纯审计字段,
// 每请求一次同步 UPDATE users 等于把一次 DB 写钉死在转发路径上; 改成内存即时更新
// (读接口走 userCache, 看到的仍是最新值) + 周期任务批量补齐 DB(见 UserRelayIPSaveDBTask)。
// 计费相关的 UserRecordUsage(月卡/余额)不走这条路, 仍然同步扣减、额度判断零滞后。
var userRelayIPPending = make(map[int]userRelayIPRecord)
var userRelayIPPendingLock sync.Mutex

// userLocks serialises the per-user read-modify-write of the cached User — balance /
// monthly_used in UserRecordUsage, last_relay_ip/at in UserRecordRelayIP. Without it two
// concurrent completions for the SAME user both read the old cached struct and the second
// userCache.Set clobbers the first's deduction: a lost update that systematically
// undercharges, and a relay-IP Set that rolls the cached balance back to a pre-deduction
// value the next quota check then trusts. A fixed shard array bounds memory; the same user
// always hashes to one lock, different users only contend on hash collision (rare, benign).
// This keeps the exact maxFloat(...) floor semantics and stays cross-DB — no dialect-specific
// atomic SQL (SQLite max() vs MySQL/Postgres GREATEST()).
const userLockShards = 256

var userLocks [userLockShards]sync.Mutex

func lockUser(userID int) *sync.Mutex {
	idx := userID % userLockShards
	if idx < 0 {
		idx += userLockShards
	}
	return &userLocks[idx]
}

// userQuotaInflight 记录每个用户**当前在途**的额度预留（金额）。
//
// 为什么需要它：UserCanRelay 以前只判断 `Balance > 0`，而扣费发生在请求结束时的
// UserRecordUsage。两次读改写之间没有耦合，于是余额只剩 0.001 时并发发出 N 个请求，
// N 个全都在扣费发生前读到「余额 > 0」而被放行 —— 实际消耗可以远超余额，且
// `maxFloat(balance-cost, 0)` 把每次扣费都截在 0，用户最终只付掉那 0.001。
// 用一把锁保护扣费只能防"丢更新"，防不住"已放行的 N 个请求"。
//
// 机制（共享单车押金）：准入时在锁内累加一笔预留，available = 余额 - 在途预留，
// available 不足则拒绝；请求结束时（中间件的 defer）把预留减回去。于是
// **超额被限制在"一个请求"的量级**，不再是 N 倍。
//
// 诚实说明边界：审批时无法预知真实成本，所以预留只是一个小额估值，
// 它把"无上限的 N 倍超支"收敛成"有上限的、受预留额度约束的超支"，不是零超支。
// 与 userRelayIPPending 不同，这里**必须**是内存态：进程重启即清零是正确语义
// （重启后不存在在途请求）。
var userQuotaInflight = make(map[int]float64)
var userQuotaInflightMu sync.RWMutex

// userQuotaReserveDefault 是单次准入的预留估值。
//
// 取值理由：余额/月卡与 InputCost/OutputCost 同币种（按百万 token 计价），
// 单次请求成本通常远小于 0.01。这个值小到不会串行化健康用户（余额 10 → 1000 并发），
// 又大到足以在余额见底时只放行一个请求。定义成 var 仅为测试可压低，
// 生产路径从不写它。
var userQuotaReserveDefault = 0.01

// userQuotaInflightEpsilon 是浮点累加残渣的归零阈值。
// float64 在 0.01 量级上的加减误差约 1e-18~1e-16；取 1e-9 留足余量，
// 既清得掉残渣，又远小于任何真实预留（最小预留是余额见底时的余额本身）。
const userQuotaInflightEpsilon = 1e-9

// userQuotaInflightOf 返回该用户当前在途预留总额。调用方必须已持有 lockUser。
func userQuotaInflightOf(userID int) float64 {
	userQuotaInflightMu.RLock()
	defer userQuotaInflightMu.RUnlock()
	return userQuotaInflight[userID]
}

func setUserQuotaInflight(userID int, value float64) {
	userQuotaInflightMu.Lock()
	defer userQuotaInflightMu.Unlock()
	userQuotaInflight[userID] = value
}

func userQuotaReserveOf(available float64) float64 {
	if available <= 0 {
		return 0
	}
	if available < userQuotaReserveDefault {
		// 余额比一个预留量子还小：把剩下的全部押上，保证"只剩一分钱"也还能发
		// 最后一次请求，但绝不放行第二个。
		return available
	}
	return userQuotaReserveDefault
}

func UserInit() error {
	ctx := context.Background()
	conn := db.GetDB().WithContext(ctx)

	var count int64
	if err := conn.Model(&model.User{}).Count(&count).Error; err != nil {
		return fmt.Errorf("failed to count users: %w", err)
	}
	if count == 0 {
		admin := model.User{
			Username: "admin",
			Password: "admin",
			Role:     model.UserRoleAdmin,
			Status:   model.UserStatusActive,
		}
		if err := admin.HashPassword(); err != nil {
			return err
		}
		if err := conn.Create(&admin).Error; err != nil {
			return err
		}
		log.Infof("initial user: admin (default password set; please change it immediately after login)")
	} else {
		var first model.User
		if err := conn.Order("id ASC").First(&first).Error; err != nil {
			return fmt.Errorf("failed to load default admin user: %w", err)
		}
		updates := map[string]any{}
		if first.Role == "" || first.Role != model.UserRoleAdmin {
			updates["role"] = model.UserRoleAdmin
		}
		if first.Status == "" || first.Status != model.UserStatusActive {
			updates["status"] = model.UserStatusActive
		}
		if len(updates) > 0 {
			if err := conn.Model(&model.User{}).Where("id = ?", first.ID).Updates(updates).Error; err != nil {
				return fmt.Errorf("failed to normalize default admin user: %w", err)
			}
		}
	}

	if err := backfillLegacyOwnership(ctx); err != nil {
		return err
	}
	return userRefreshCache(ctx)
}

func backfillLegacyOwnership(ctx context.Context) error {
	return backfillLegacyOwnershipDB(db.GetDB().WithContext(ctx))
}

func backfillLegacyOwnershipDB(conn *gorm.DB) error {
	var admin model.User
	if err := conn.Select("id").Where("role = ?", model.UserRoleAdmin).Order("id").First(&admin).Error; err != nil {
		return fmt.Errorf("default admin user not found: %w", err)
	}
	if conn.Migrator().HasColumn(&model.APIKey{}, "user_id") {
		if err := conn.Model(&model.APIKey{}).Where("user_id = 0 OR user_id IS NULL").Update("user_id", admin.ID).Error; err != nil {
			return fmt.Errorf("failed to backfill api key owner: %w", err)
		}
	}
	if conn.Migrator().HasColumn(&model.RelayLog{}, "user_id") {
		if err := conn.Model(&model.RelayLog{}).Where("user_id = 0 OR user_id IS NULL").Update("user_id", admin.ID).Error; err != nil {
			return fmt.Errorf("failed to backfill relay log owner: %w", err)
		}
	}
	return nil
}

func userRefreshCache(ctx context.Context) error {
	// Rare full reload: fence the DB snapshot through publication against money writers.
	for i := range userLocks {
		userLocks[i].Lock()
		defer userLocks[i].Unlock()
	}
	var users []model.User
	if err := db.GetDB().WithContext(ctx).Find(&users).Error; err != nil {
		return err
	}
	byID := make(map[int]model.User, len(users))
	byName := make(map[string]int, len(users))
	for _, user := range users {
		user.Normalize()
		byID[user.ID] = user
		byName[normalizeUsername(user.Username)] = user.ID
	}
	userOverlayPendingBilling(byID)
	userCache.ReplaceAll(byID)
	userNameIDMap.ReplaceAll(byName)
	return nil
}

func UserList(ctx context.Context) ([]model.User, error) {
	users := make([]model.User, 0)
	if err := db.GetDB().WithContext(ctx).Order("id ASC").Find(&users).Error; err != nil {
		return nil, err
	}
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	for i := range users {
		users[i].Normalize()
		attachUserAccessPlans(&users[i])
	}
	return users, nil
}

func UserDefaultAdmin(ctx context.Context) (model.User, error) {
	var user model.User
	if err := db.GetDB().WithContext(ctx).Where("role = ?", model.UserRoleAdmin).Order("id ASC").First(&user).Error; err != nil {
		return model.User{}, fmt.Errorf("default admin user not found: %w", err)
	}
	user.Normalize()
	return user, nil
}

func UserGet(id int) (model.User, error) {
	user, ok := userCache.Get(id)
	if !ok {
		return model.User{}, fmt.Errorf("user not found")
	}
	user.Normalize()
	return userBillingLimitCached(user), nil
}

func UserGetByUsername(username string) (model.User, error) {
	id, ok := userNameIDMap.Get(normalizeUsername(username))
	if !ok {
		return model.User{}, fmt.Errorf("user not found")
	}
	return UserGet(id)
}

func UserUsageRank(ctx context.Context) ([]model.UserUsageSummary, error) {
	users, err := UserList(ctx)
	if err != nil {
		return nil, err
	}
	summaries := make(map[int]model.UserUsageSummary, len(users))
	for _, user := range users {
		summaries[user.ID] = model.UserUsageSummary{
			UserID:   user.ID,
			Username: user.Username,
			Role:     user.Role,
		}
	}
	keys, err := APIKeyListAll(ctx)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		summary, ok := summaries[key.UserID]
		if !ok {
			continue
		}
		stats := StatsAPIKeyGet(key.ID)
		summary.RequestSuccess += stats.RequestSuccess
		summary.RequestFailed += stats.RequestFailed
		summary.InputToken += stats.InputToken
		summary.OutputToken += stats.OutputToken
		summary.TotalCost += stats.InputCost + stats.OutputCost
		summaries[key.UserID] = summary
	}
	result := make([]model.UserUsageSummary, 0, len(summaries))
	for _, summary := range summaries {
		result = append(result, summary)
	}
	return result, nil
}

func validateUserRoleStatus(role model.UserRole, status model.UserStatus) error {
	if role != model.UserRoleAdmin && role != model.UserRoleUser {
		return fmt.Errorf("invalid user role")
	}
	if status != model.UserStatusActive && status != model.UserStatusDisabled {
		return fmt.Errorf("invalid user status")
	}
	return nil
}

func ensureAdminKeepsAccess(user model.User, nextRole model.UserRole, nextStatus model.UserStatus, actorID int, ctx context.Context) error {
	if user.Role != model.UserRoleAdmin {
		return nil
	}
	if nextRole == model.UserRoleAdmin && nextStatus == model.UserStatusActive {
		return nil
	}
	if user.ID == actorID {
		return fmt.Errorf("cannot remove admin access from yourself")
	}
	var count int64
	err := db.GetDB().WithContext(ctx).
		Model(&model.User{}).
		Where("id <> ? AND role = ? AND status = ?", user.ID, model.UserRoleAdmin, model.UserStatusActive).
		Count(&count).Error
	if err != nil {
		return err
	}
	if count == 0 {
		return fmt.Errorf("at least one active admin is required")
	}
	return nil
}

func normalizeUsername(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}

func normalizeRequestIP(ip string) string {
	ip = strings.TrimSpace(ip)
	if len(ip) > 128 {
		return ip[:128]
	}
	return ip
}
