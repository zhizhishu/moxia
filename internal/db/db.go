package db

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/zhizhishu/moxia/internal/db/migrate"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

var db, readDB *gorm.DB

const maxIdleConns = 10

func InitDB(dbType, dsn string, debug bool) error {
	_ = closeReadDB()
	var err error
	// Single-statement writes are already atomic. Do not wrap each relay log, stats,
	// or session write in BEGIN/COMMIT and force SQLite writers to fight for locks.
	// Explicit transactions remain unchanged. Limit batches to 100 rows to stay
	// below SQLite's bind-variable and MySQL's packet limits for wide relay logs.
	gormConfig := gorm.Config{Logger: logger.Discard, SkipDefaultTransaction: true, CreateBatchSize: 100}
	if debug {
		gormConfig.Logger = logger.Default.LogMode(logger.Info)
	}

	switch dbType {
	case "sqlite":
		db, err = initSQLite(dsn, &gormConfig)
	case "mysql":
		db, err = initMySQL(dsn, &gormConfig)
	case "postgres", "postgresql":
		db, err = initPostgres(dsn, &gormConfig)
	default:
		return fmt.Errorf("unsupported database type: %s", dbType)
	}

	if err != nil {
		return err
	}

	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	configurePool(dbType, sqlDB)

	if err := migrate.BeforeAutoMigrate(db); err != nil {
		return err
	}
	autoMigrateModels := []any{
		&model.User{},
		&model.UserPause{},
		&model.UserCheckIn{},
		&model.UserBalanceLog{},
		&model.UserQuotaPolicy{},
		&model.UserQuotaWindow{},
		&model.UserQuotaReceipt{},
		&model.UserAccessSeen{},
		// 客户端指纹：新表只走这份名单（不另写一次性迁移，理由见下面检测表的注释）。
		&model.UserClientFingerprint{},
		&model.Channel{},
		&model.ChannelKey{},
		&model.FingerprintProfile{},
		&model.AccessRouteProfile{},
		&model.AccessRouteRule{},
		&model.AccessRouteTarget{},
		&model.AccessBillingProfile{},
		&model.AccessBillingModelRule{},
		&model.AccessPlan{},
		// 方案成员（显式 (plan_id, channel_id)），同步只给成员建 route target。
		&model.AccessPlanChannel{},
		&model.APIKeyAccessPlan{},
		&model.UserAccessPlan{},
		&model.LLMInfo{},
		&model.PriceSyncRun{},
		&model.APIKey{},
		&model.RedeemCode{},
		&model.Setting{},
		&model.StatsTotal{},
		&model.StatsDaily{},
		&model.StatsHourly{},
		&model.StatsModel{},
		&model.StatsChannel{},
		&model.StatsAPIKey{},
		// 日志删除前折叠的轻量用量（stats_usage_rollups）：独立保留期 stats_keep_period，
		// 同样只走这份名单，每次启动对齐结构（migrate/038 只兜底跑了一半的库）。
		&model.StatsUsageRollup{},
		&model.RelayLog{},
		&model.RelayLogImage{},
		&model.RelayLogAttachment{},
		&model.RelayLogBodyChunk{},
		&model.RelayLogBodyRef{},
		&model.RelayLogBodyWork{},
		&model.RelayLogBodyCursor{},
		// 🔴 日志搜索投影表与它的回填标记同样必须在这份名单里，理由与下面的检测表相同：
		// 只靠 migrate/014 建表，等于把"表在不在"押在一次性迁移的执行历史上。
		// 名单里有它，任何老库（014 记成已执行而表不在、表被删过、标记表是旧结构）
		// 每次启动都会先把结构对齐；表是空的由 014 发现并从头回填（分批、有预算、
		// 剩下的交给后台循环，见 migrate/014.go 与 op.RelayLogSearchBackfillStart）。
		&model.RelayLogSearchIndex{},
		&migrate.RelayLogSearchBackfillState{},
		// 🔴 检测任务/结果必须留在这份名单里，不能只靠 migrate/015 建表。
		//
		// 015 是一次性迁移：它建表时用的是**当时**的结构，跑完就记成"已执行"，
		// 之后再也不会跑第二遍。于是给 ModelAuditResult 加字段（attempt /
		// next_retry_at）时，新装的库和 CI 都正常（从零建表，字段齐），
		// 而已经在跑的生产库那张表还是旧结构 → 每次入队 INSERT 都报
		// "table model_audit_results has no column named attempt"，
		// 任务建出来了、结果行一条也写不进去，队列永远空转。
		// 生产上真栽过这一次（2026-10-27）。放在这里，每次启动都会对齐结构。
		&model.ModelAuditJob{},
		&model.ModelAuditResult{},
		// 鹈鹕测试（创作题并排看）：独立一张表，7 天自动清理、收藏保留。
		&model.ModelAuditCreative{},
		&model.ModelAuditCreativeRound{},
		// 提示词规则（feat/prompt-rules）：新表只需在这份名单里，让每次启动自动对齐结构。
		&model.PromptRule{},
		// hlwy 基准表：同样只走这份名单，不另写一次性迁移。
		// 它和检测表是两条独立的生命周期（基准比结果活得久），但「表在不在」
		// 这个坑一样，所以一并放在这里每次启动对齐结构。
		&model.ModelAuditHlwyBaseline{},
		// 管理员手动红队评估记录独立于模型真伪检测，不混用审计样本或配额。
		&model.RedTeamLabRun{},
		// V2 授权对抗评估有独立版本、运行、轮次与跨实例 fail-closed 执行锁。
		// 不修改旧 RedTeamLabRun 或模型真伪检测表。
		&model.RedTeamV2Case{},
		&model.RedTeamV2Revision{},
		&model.RedTeamV2Run{},
		&model.RedTeamV2Turn{},
		&model.RedTeamV2Review{},
		&model.RedTeamV2Lane{},
		// 分词器可信基线：同理只走这份名单，不另写一次性迁移。
		&model.TokenizerBaseline{},
		&model.ResponseSession{},
		&model.VideoTask{},
		&model.MidjourneyTask{},
		&model.ImageTask{},
		&model.BatchImageJob{},
		&model.BatchImageItem{},
		// 风控审查逐笔记账（next-1129 第 8 件，平台自担费用口径）。
		&model.RequestAuditRecord{},
		&model.AuditSettingChange{},
		&model.AssistantMemory{},
		&model.AuditReview{},
		// 凭据脱敏实证遥测（redact_events）：同样只走这份名单，每次启动对齐结构
		// （migrate/039 只兜底跑了一半的库）。这张表不进备份。
		&model.RedactEvent{},
		&migrate.MigrationRecord{},
	}
	if err := dropMySQLTextDefaults(db, autoMigrateModels); err != nil {
		return err
	}
	if err := prepareBodyChunkSchema(db); err != nil {
		return err
	}
	if err := db.AutoMigrate(autoMigrateModels...); err != nil {
		return err
	}
	// 搜索投影表的"已补齐"标记要在任何迁移/搜索读它之前核对一次: 表若是刚被上面的
	// AutoMigrate 重新建出来的空表, 旧标记的 complete=true 就是假的。失败只记日志——
	// 核对不了时 014 与后台回填还会再核对, 不该为此挡住启动。
	if _, err := migrate.ReconcileRelayLogSearchBackfillMarker(db); err != nil {
		log.Warnf("relay_log_search marker check failed: %v", err)
	}
	if err := migrate.AfterAutoMigrate(db); err != nil {
		return err
	}
	if err := migrate.EnsureBatchWalletFence(db); err != nil {
		return err
	}
	if dbType == "sqlite" {
		if err := migrate.EnsureLogMeter(db); err != nil {
			return err
		}
		if err := attachSQLiteReadPool(dsn, &gormConfig); err != nil {
			return err
		}
	}
	// Postgres: schema changes during migrations can invalidate cached prepared plans
	// (e.g. "cached plan must not change result type"). The pgx driver keeps its own
	// per-connection statement cache, so DEALLOCATE ALL / DISCARD ALL only cleared the
	// server side and the next query on that connection failed with
	// `prepared statement "stmtcache_..." does not exist`. Closing the idle connections
	// drops the server-side statements and the driver cache together.
	if db.Dialector != nil && db.Dialector.Name() == "postgres" {
		sqlDB.SetMaxIdleConns(0)
		sqlDB.SetMaxIdleConns(maxIdleConns)
	}
	return nil
}

func configurePool(dbType string, sqlDB *sql.DB) {
	if dbType == "sqlite" {
		sqlDB.SetMaxIdleConns(4)
		sqlDB.SetMaxOpenConns(16)
	} else {
		sqlDB.SetMaxIdleConns(maxIdleConns)
		sqlDB.SetMaxOpenConns(100)
	}
	sqlDB.SetConnMaxLifetime(time.Hour)
	sqlDB.SetConnMaxIdleTime(10 * time.Minute)
}

func attachSQLiteReadPool(dsn string, gormConfig *gorm.Config) error {
	if !isSQLiteFileDSN(dsn) {
		return nil
	}
	var err error
	readDB, err = initSQLiteReadOnly(dsn, gormConfig)
	return err
}

// PostgreSQL has no BLOB type. Only this pool’s cached model schema uses bytea.
func prepareBodyChunkSchema(conn *gorm.DB) error {
	if conn.Dialector.Name() != "postgres" {
		return nil
	}
	stmt := &gorm.Statement{DB: conn}
	if err := stmt.Parse(&model.RelayLogBodyChunk{}); err != nil {
		return err
	}
	stmt.Schema.LookUpField("Data").DataType = schema.Bytes
	return nil
}

// SQLiteBusyTimeoutMs 是每条 SQLite 连接的默认 busy_timeout（DSN 里设置）。
// 后台 WAL 检查点会在借来的连接上临时调低它，用完必须恢复成这个值再还回连接池。
const SQLiteBusyTimeoutMs = 30000

// SQLiteJournalSizeLimitBytes caps the WAL file retained after a successful reset.
// WAL normally reuses pages: without a cap a single long reader during a backfill
// can leave a multi-GB file indefinitely. Keep 128 MiB of reusable headroom rather
// than truncating on every checkpoint. The periodic checkpoint still handles the
// case where long-lived readers have prevented a reset in the first place.
const SQLiteJournalSizeLimitBytes = 128 << 20

func initSQLite(path string, config *gorm.Config) (*gorm.DB, error) {
	// glebarez/sqlite (pure-Go modernc) requires _pragma=name(value), not mattn's
	// _journal_mode or _synchronous options. WAL allows concurrent readers;
	// NORMAL avoids an fsync per commit. Leave the historic foreign-key setting
	// alone: changing it would reject writes to pre-existing orphan rows.
	// Changing auto_vacuum requires VACUUM; EXCLUSIVE locking would negate WAL.
	params := []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=synchronous(NORMAL)",
		fmt.Sprintf("_pragma=busy_timeout(%d)", SQLiteBusyTimeoutMs),
		"_pragma=cache_size(10000)",
		"_pragma=mmap_size(268435456)",
		fmt.Sprintf("_pragma=journal_size_limit(%d)", SQLiteJournalSizeLimitBytes),
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return gorm.Open(sqlite.Open(path+sep+strings.Join(params, "&")), config)
}

func isSQLiteFileDSN(dsn string) bool {
	base, query, _ := strings.Cut(dsn, "?")
	if strings.HasPrefix(base, "file:") {
		base, _ = url.PathUnescape(strings.TrimPrefix(base, "file:"))
	}
	opts, err := url.ParseQuery(query)
	return err == nil && base != "" && base != ":memory:" && !strings.EqualFold(opts.Get("mode"), "memory")
}

func initSQLiteReadOnly(dsn string, config *gorm.Config) (*gorm.DB, error) {
	base, query, _ := strings.Cut(dsn, "?")
	opts, err := url.ParseQuery(query)
	if err != nil {
		return nil, err
	}
	// Retain URI options (including VFS), but never replay the writer’s PRAGMAs.
	opts.Del("_pragma")
	if strings.HasPrefix(base, "file:") {
		opts.Set("mode", "ro")
	}
	for _, pragma := range []string{"query_only(1)", fmt.Sprintf("busy_timeout(%d)", SQLiteBusyTimeoutMs), "cache_size(10000)", "mmap_size(268435456)"} {
		opts.Add("_pragma", pragma)
	}
	conn, err := gorm.Open(sqlite.Open(base+"?"+opts.Encode()), config)
	if err != nil {
		return nil, err
	}
	pool, err := conn.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxIdleConns(8)
	pool.SetMaxOpenConns(16)
	pool.SetConnMaxLifetime(time.Hour)
	pool.SetConnMaxIdleTime(10 * time.Minute)
	return conn, nil
}

func initMySQL(dsn string, config *gorm.Config) (*gorm.DB, error) {
	// DSN 格式: user:password@tcp(host:port)/dbname?charset=utf8mb4&parseTime=True&loc=Local
	if !strings.Contains(dsn, "?") {
		dsn += "?charset=utf8mb4&parseTime=True&loc=Local"
	}
	return gorm.Open(mysql.Open(dsn), config)
}

func initPostgres(dsn string, config *gorm.Config) (*gorm.DB, error) {
	// DSN 格式: host=localhost user=postgres password=xxx dbname=octopus port=5432 sslmode=disable
	return gorm.Open(postgres.Open(dsn), config)
}

func closeReadDB() error {
	old := readDB
	readDB = nil
	if old == nil || old == db {
		return nil
	}
	pool, err := old.DB()
	if err != nil {
		return err
	}
	return pool.Close()
}

func Close() error {
	readErr := closeReadDB()
	if db == nil {
		return readErr
	}
	sqlDB, err := db.DB()
	if err != nil {
		return errors.Join(readErr, err)
	}
	return errors.Join(readErr, sqlDB.Close())
}

func GetDB() *gorm.DB {
	return db
}

func GetReadDB() *gorm.DB {
	if readDB != nil {
		return readDB
	}
	return db
}
