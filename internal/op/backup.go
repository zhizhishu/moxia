package op

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// dbDumpVersion 3 起备份带方案 / 路由 / 计费 / 绑定九张表（见 model.DBDump）。
// 3 只加数组、不改旧字段：v1、v2 备份照常导入，旧版本二进制拒收 v3（版本只单向前进）。
// V5 preserves legacy debit/refund evidence; V4 writers must refuse it.
const dbDumpVersion = 5

func DBExportAll(ctx context.Context, includeLogs, includeStats bool) (*model.DBDump, error) {
	conn := db.GetDB().WithContext(ctx)
	options := &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
	if db.IsSQLite(conn) {
		options = nil // SQLite pins a snapshot at the first read of a transaction.
	}
	var dump *model.DBDump
	err := conn.Transaction(func(tx *gorm.DB) error {
		var err error
		dump, err = exportDBSnapshot(tx, includeLogs, includeStats)
		return err
	}, options)
	if err != nil {
		return nil, err
	}
	if includeLogs {
		if err := RelayLogHydrateBodies(ctx, dump.RelayLogs); err != nil {
			return nil, fmt.Errorf("hydrate relay_logs: %w", err)
		}
	}
	return dump, nil
}

func exportDBSnapshot(conn *gorm.DB, includeLogs, includeStats bool) (*model.DBDump, error) {
	d := &model.DBDump{
		Version:      dbDumpVersion,
		ExportedAt:   time.Now().UTC(),
		IncludeLogs:  includeLogs,
		IncludeStats: includeStats,
	}

	if err := conn.Find(&d.Users).Error; err != nil {
		return nil, fmt.Errorf("export users: %w", err)
	}
	if err := conn.Find(&d.Channels).Error; err != nil {
		return nil, fmt.Errorf("export channels: %w", err)
	}
	if err := conn.Find(&d.ChannelKeys).Error; err != nil {
		return nil, fmt.Errorf("export channel_keys: %w", err)
	}
	if err := conn.Find(&d.LLMInfos).Error; err != nil {
		return nil, fmt.Errorf("export llm_infos: %w", err)
	}
	if err := conn.Find(&d.APIKeys).Error; err != nil {
		return nil, fmt.Errorf("export api_keys: %w", err)
	}
	if err := conn.Find(&d.RedeemCodes).Error; err != nil {
		return nil, fmt.Errorf("export redeem_codes: %w", err)
	}
	if err := conn.Find(&d.Settings).Error; err != nil {
		return nil, fmt.Errorf("export settings: %w", err)
	}
	if err := exportAccessPlanTables(conn, d); err != nil {
		return nil, err
	}

	if err := exportWalletTables(conn, d); err != nil {
		return nil, err
	}

	if includeStats {
		if err := conn.Find(&d.StatsTotal).Error; err != nil {
			return nil, fmt.Errorf("export stats_total: %w", err)
		}
		if err := conn.Find(&d.StatsDaily).Error; err != nil {
			return nil, fmt.Errorf("export stats_daily: %w", err)
		}
		if err := conn.Find(&d.StatsHourly).Error; err != nil {
			return nil, fmt.Errorf("export stats_hourly: %w", err)
		}
		if err := conn.Find(&d.StatsModel).Error; err != nil {
			return nil, fmt.Errorf("export stats_model: %w", err)
		}
		if err := conn.Find(&d.StatsChannel).Error; err != nil {
			return nil, fmt.Errorf("export stats_channel: %w", err)
		}
		if err := conn.Find(&d.StatsAPIKey).Error; err != nil {
			return nil, fmt.Errorf("export stats_api_key: %w", err)
		}
	}

	if includeLogs {
		if err := conn.Find(&d.RelayLogs).Error; err != nil {
			return nil, fmt.Errorf("export relay_logs: %w", err)
		}
	}

	return d, nil
}

// ImportCacheRefreshError reports an import that WAS committed but whose cache
// refresh then failed. Callers must surface this as its own outcome: the DB holds
// the imported data, so reporting a plain "import failed" would be a lie.
type ImportCacheRefreshError struct{ Err error }

func (e *ImportCacheRefreshError) Error() string {
	return fmt.Sprintf("import was committed but cache refresh failed: %v", e.Err)
}

func (e *ImportCacheRefreshError) Unwrap() error { return e.Err }

// importMu serializes whole imports. It is deliberately NOT settingWriteMu: the runtime
// cache reload seeds the built-in fingerprint presets, whose seeds are derived from the
// internally managed instance seed. Keep runtime reload outside the settings lock so
// internal identity initialization never becomes part of ordinary settings writes.
//
// Without this lock two concurrent imports interleave that preset seeding and one of them
// fails with a UNIQUE constraint on the preset name, which surfaced as a spurious
// "import was committed but cache refresh failed" for an admin who did nothing wrong.
//
// Lock order: importMu -> settingWriteMu. Nothing that holds settingWriteMu ever takes
// importMu, so the order cannot invert.
var importMu sync.Mutex

// ImportAndInitCache is the entry point for a DB import: it commits the import and
// republishes every cache, holding settingWriteMu from before the settings upsert until
// the settings snapshot is published. That window is what stops a concurrent settings
// save from being reverted by a refresh reading the pre-import snapshot.
func ImportAndInitCache(ctx context.Context, dump *model.DBDump) (*model.DBImportResult, error) {
	importMu.Lock()
	defer importMu.Unlock()
	res, err := importAndRefreshSettingsLocked(ctx, dump)
	if err != nil {
		return res, err
	}
	// 备份里可能带着另一种日志模式：导入后让运行日志级别跟上（到点的调试会被自动关掉）。
	LogModeApply()
	refreshCtx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	if err := refreshRuntimeCaches(refreshCtx); err != nil {
		return res, &ImportCacheRefreshError{Err: err}
	}
	return res, nil
}

// importAndRefreshSettingsLocked commits the import and republishes the settings
// snapshot as one write-locked step. The lock is scoped to this function on purpose:
// the other caches do not read the settings cache, so they must not lengthen the
// window a concurrent settings save spends waiting. One cache does reload inside that
// window: DBImportIncremental refreshes the access-plan cache itself (that path reads no
// settings), because the incremental import entry point must leave the cache consistent
// even when it is called directly instead of through ImportAndInitCache.
func importAndRefreshSettingsLocked(ctx context.Context, dump *model.DBDump) (*model.DBImportResult, error) {
	settingWriteMu.Lock()
	defer settingWriteMu.Unlock()
	res, err := DBImportIncremental(ctx, dump)
	if err != nil {
		// res 也要带回去：提交成功但方案缓存刷新失败时，调用方靠它说明“已写入的行”。
		return res, err
	}
	if err := settingRefreshCacheLocked(ctx); err != nil {
		return res, &ImportCacheRefreshError{Err: err}
	}
	return res, nil
}

func DBImportIncremental(ctx context.Context, dump *model.DBDump) (*model.DBImportResult, error) {
	if dump == nil {
		return nil, fmt.Errorf("empty dump")
	}

	if dump.Version != 0 && dump.Version > dbDumpVersion {
		return nil, fmt.Errorf("unsupported dump version: %d", dump.Version)
	}

	res := &model.DBImportResult{RowsAffected: map[string]int64{}}

	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if err := checkBackupWriter(tx); err != nil {
			return err
		}
		// base tables
		if n, err := createDoNothing(tx, dump.Users); err != nil {
			return fmt.Errorf("import users: %w", err)
		} else {
			res.RowsAffected["users"] = n
		}
		preExistingChannels, err := existingChannelIDsForImport(tx, dump)
		if err != nil {
			return err
		}
		if n, err := createBackupSwitches(tx, dump.Version, dump.Channels, func(v model.Channel) (int, bool) { return v.ID, v.Enabled }, prepareImportedChannel); err != nil {
			return fmt.Errorf("import channels: %w", err)
		} else {
			res.RowsAffected["channels"] = n
		}
		if n, err := createBackupSwitches(tx, dump.Version, dump.ChannelKeys, func(v model.ChannelKey) (int, bool) { return v.ID, v.Enabled }, func(key *model.ChannelKey) error {
			generation, err := localChannelGenerationForImport(tx, key.ChannelID)
			if err != nil {
				return err
			}
			key.CredentialGeneration = generation
			return nil
		}); err != nil {
			return fmt.Errorf("import channel_keys: %w", err)
		} else {
			res.RowsAffected["channel_keys"] = n
		}
		if n, err := createUpsertAll(tx, dump.LLMInfos, []clause.Column{{Name: "name"}}); err != nil {
			return fmt.Errorf("import llm_infos: %w", err)
		} else {
			res.RowsAffected["llm_infos"] = n
		}
		if n, err := createBackupSwitches(tx, dump.Version, dump.APIKeys, func(v model.APIKey) (int, bool) { return v.ID, v.Enabled }, nil); err != nil {
			return fmt.Errorf("import api_keys: %w", err)
		} else {
			res.RowsAffected["api_keys"] = n
		}
		if n, err := createDoNothing(tx, dump.RedeemCodes); err != nil {
			return fmt.Errorf("import redeem_codes: %w", err)
		} else {
			res.RowsAffected["redeem_codes"] = n
		}
		if n, err := createUpsertSettings(tx, dump.Settings); err != nil {
			return fmt.Errorf("import settings: %w", err)
		} else {
			res.RowsAffected["settings"] = n
		}
		// 方案段必须排在 users / api_keys 之后：绑定与主档列都指向上面刚写的行。
		if err := importAccessPlanTables(tx, dump, res, preExistingChannels); err != nil {
			return err
		}

		if err := importWalletTables(tx, dump, res); err != nil {
			return err
		}

		if dump.IncludeStats {
			if n, err := createUpsertAll(tx, dump.StatsTotal, []clause.Column{{Name: "id"}}); err != nil {
				return fmt.Errorf("import stats_total: %w", err)
			} else {
				res.RowsAffected["stats_total"] = n
			}
			if n, err := createUpsertAll(tx, dump.StatsDaily, []clause.Column{{Name: "date"}}); err != nil {
				return fmt.Errorf("import stats_daily: %w", err)
			} else {
				res.RowsAffected["stats_daily"] = n
			}
			if n, err := createUpsertAll(tx, dump.StatsHourly, []clause.Column{{Name: "hour"}}); err != nil {
				return fmt.Errorf("import stats_hourly: %w", err)
			} else {
				res.RowsAffected["stats_hourly"] = n
			}
			if n, err := createUpsertAll(tx, dump.StatsModel, []clause.Column{{Name: "id"}}); err != nil {
				return fmt.Errorf("import stats_model: %w", err)
			} else {
				res.RowsAffected["stats_model"] = n
			}
			if n, err := createUpsertAll(tx, dump.StatsChannel, []clause.Column{{Name: "channel_id"}}); err != nil {
				return fmt.Errorf("import stats_channel: %w", err)
			} else {
				res.RowsAffected["stats_channel"] = n
			}
			if n, err := createUpsertAll(tx, dump.StatsAPIKey, []clause.Column{{Name: "api_key_id"}}); err != nil {
				return fmt.Errorf("import stats_api_key: %w", err)
			} else {
				res.RowsAffected["stats_api_key"] = n
			}
		}

		if dump.IncludeLogs {
			if n, err := createDoNothing(tx, dump.RelayLogs); err != nil {
				return fmt.Errorf("import relay_logs: %w", err)
			} else {
				res.RowsAffected["relay_logs"] = n
			}
		}

		return backfillLegacyOwnershipDB(tx)
	})
	if err != nil {
		return nil, err
	}
	// 事务已提交：方案 / 路由 / 绑定缓存必须在这里重建，不能只指望 ImportAndInitCache ——
	// DBImportIncremental 本身是既有公开入口（测试与后台直接调它）。提交之后的失败只能
	// 报「已提交但刷新失败」，不能谎称导入失败。
	if err := accessPlanRefreshCache(ctx); err != nil {
		return res, &ImportCacheRefreshError{Err: err}
	}
	// Channel rows/keys and the access-plan graph imported in this transaction
	// carry reissued local revisions/generations; republish the channel cache so
	// direct DBImportIncremental callers see the same committed versions.
	if err := channelRefreshCache(ctx); err != nil {
		return res, &ImportCacheRefreshError{Err: err}
	}
	return res, nil
}

// existingChannelIDsForImport records which channel ids were already local
// before this import transaction inserted any rows. Access-plan import only
// bumps revisions for these existing channels; freshly imported channels keep
// the fresh local 1/1 version issued by prepareImportedChannel.
func existingChannelIDsForImport(tx *gorm.DB, dump *model.DBDump) (map[int]struct{}, error) {
	out := make(map[int]struct{})
	if tx == nil || !tx.Migrator().HasTable(&model.Channel{}) {
		return out, nil
	}
	seen := make(map[int]struct{})
	ids := make([]int, 0)
	add := func(id int) {
		if id <= 0 {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, row := range dump.Channels {
		add(row.ID)
	}
	for _, row := range dump.ChannelKeys {
		add(row.ChannelID)
	}
	for _, row := range dump.AccessPlanChannels {
		add(row.ChannelID)
	}
	for _, row := range dump.AccessRouteTargets {
		add(row.ChannelID)
	}
	// Old ownership matters when an imported row moves a relationship from channel
	// A to channel B: A is no longer named by the dump but must still be bumped.
	if scope, err := collectImportedAccessScopeQ2(tx, dump); err != nil {
		return nil, err
	} else {
		for _, id := range scope.channelList() {
			add(id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	found := make([]int, 0, len(ids))
	if err := tx.Model(&model.Channel{}).Where("id IN ?", ids).Pluck("id", &found).Error; err != nil {
		return nil, fmt.Errorf("load existing imported channel ids: %w", err)
	}
	for _, id := range found {
		out[id] = struct{}{}
	}
	return out, nil
}

// prepareImportedChannel sanitizes one imported channel row before insertion:
// brand prompt markers converge and local versions are reissued (external
// config_revision / credential_generation are never trusted).
func prepareImportedChannel(channel *model.Channel) error {
	if channel == nil {
		return nil
	}
	channel.SystemPromptOverride = model.RewriteBrandPromptMarker(channel.SystemPromptOverride)
	channel.ConfigRevision = 1
	channel.CredentialGeneration = 1
	for i := range channel.Keys {
		channel.Keys[i].CredentialGeneration = 1
	}
	return nil
}

func createDoNothing[T any](tx *gorm.DB, rows []T) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows)
	return result.RowsAffected, result.Error
}

func createUpsertAll[T any](tx *gorm.DB, rows []T, columns []clause.Column) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	result := tx.Clauses(clause.OnConflict{
		Columns:   columns,
		UpdateAll: true,
	}).Create(&rows)
	return result.RowsAffected, result.Error
}

func createUpsertSettings(tx *gorm.DB, rows []model.Setting) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	prepared, err := prepareImportedSettings(tx, rows)
	if err != nil {
		return 0, err
	}
	if len(prepared) == 0 {
		return 0, nil
	}
	result := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value"}),
	}).Create(&prepared)
	return result.RowsAffected, result.Error
}

// prepareImportedSettings 在落库前保护实例身份、秘密与历史配置边界。
//
// 原始的盲 upsert 能直接把一个秘密覆盖成占位符，也能把改名前的旧写法写回库里：
//
//  1. 秘密类设置只要值是**保留哨兵**（现行 __MOXIA_SECRET_KEPT__ 或改名前的
//     __OCTOPUS_SECRET_KEPT__）就整行丢弃——那不是一个真值，是前端/备份里“保持
//     原值”的意思。导入不是保存，没有“原值”可保，所以只能保留库里的真秘密，
//     绝不能把哨兵本身写成秘密。
//  2. proxy_url 的密码位是显示用的 ***，导入时用库里已有密码合回去（与设置页
//     同一份 MergeProxyURLPassword）；库里没有密码就按原样（去掉占位）写。
//  3. 其余值过 model.NormalizeBrandSettingValueOnImport：旧备份里的 octopus_standard /
//     旧默认 FromName / 生成型提示词块统一收敛成现行写法。迁移 035 早就在启动时
//     记过账也不会让这条路失效——它每次导入都跑。
func prepareImportedSettings(tx *gorm.DB, rows []model.Setting) ([]model.Setting, error) {
	prepared := make([]model.Setting, 0, len(rows))
	for _, row := range rows {
		// 实例身份只能由内部初始化，增量导入既不能覆盖也不能预先植入。
		if row.Key == "" || row.Key == model.SettingKeyFingerprintInstanceID {
			continue
		}
		if model.IsSecretSettingKey(row.Key) && model.IsSecretMaskValue(row.Value) {
			continue
		}
		value := row.Value
		if row.Key == model.SettingKeyProxyURL {
			stored, err := storedSettingValueForImport(tx, row.Key)
			if err != nil {
				return nil, err
			}
			value = model.MergeProxyURLPassword(value, stored)
		}
		value = model.NormalizeBrandSettingValueOnImport(row.Key, value)
		prepared = append(prepared, model.Setting{Key: row.Key, Value: value})
	}
	return prepared, nil
}

// storedSettingValueForImport 在导入事务里读现有值（用在需要与库内真值合并的
// 设置项上，目前只有 proxy_url）。没有该行不算错：空串就是“库里没密码”。
func storedSettingValueForImport(tx *gorm.DB, key model.SettingKey) (string, error) {
	var stored model.Setting
	if err := tx.Where(model.SettingKeyIs(key)).Limit(1).Find(&stored).Error; err != nil {
		return "", fmt.Errorf("read stored %s: %w", key, err)
	}
	return stored.Value, nil
}
