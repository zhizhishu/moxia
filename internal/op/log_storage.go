package op

// 日志存储容量：精确统计与有界收缩。
//
// 这一对函数替代了原先的 relayLogStorageRows —— 那个实现把整张 relay_logs 的
// request_content / response_content 一次性 Find 进内存再算大小。生产上日志
// 几十万行、正文常在几百字节到几十 KB，于是"统计容量"这个动作本身要吃掉几十 GB
// 内存：进程被 OOM 杀掉 → 清理没跑完 → 日志继续涨 → 下次再被杀，形成死循环。
// 磁盘从 10GB 上限一路涨到 59GB 就是这么来的。
//
// 现在的做法：
//   - 统计走 SQL 聚合(SUM(LENGTH(...)))，只在 DB 内累加，Go 侧内存恒定；
//   - 删除按 id 分批，每批之间让出，不会一次构造出巨大的 IN 列表；
//   - 额外计算搜索投影表的真实占用，让上限把副本也算进去(否则副本无限增长)。
//
// 注意 relayLogApproxBytes 的"每行 +256 结构性开销"在 SQL 里也保留了(256.0*COUNT)，
// 这样容量数字与历史口径、与前端显示保持一致，不会突然"变小"而让人误以为少了日志。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// The application uses one active database. Cache the capability for that root
// handle only (not a GORM session/transaction), so reopening a DB probes again.
var relayLogStorageDialect = struct {
	sync.Mutex
	db             *gorm.DB
	hasOctetLength bool
}{}

func relayLogHasOctetLength(ctx context.Context, conn *gorm.DB) (bool, error) {
	if conn.Dialector.Name() != "sqlite" {
		// MySQL and PostgreSQL both support OCTET_LENGTH for text columns.
		return true, nil
	}
	relayLogStorageDialect.Lock()
	defer relayLogStorageDialect.Unlock()
	if relayLogStorageDialect.db != conn {
		var size int
		err := conn.WithContext(ctx).Raw("SELECT OCTET_LENGTH('')").Row().Scan(&size)
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such function: octet_length") {
			return false, err // A canceled/busy probe is not a capability result.
		}
		relayLogStorageDialect.db = conn
		relayLogStorageDialect.hasOctetLength = err == nil
	}
	return relayLogStorageDialect.hasOctetLength, nil
}

// Keep the column bare: SQLite can answer OCTET_LENGTH(column) from its
// record header, without fetching large text/blob payloads from overflow pages.
func relayLogColumnBytesSQL(column string, hasOctetLength bool) string {
	if hasOctetLength {
		return "COALESCE(OCTET_LENGTH(" + column + "),0)"
	}
	return "COALESCE(LENGTH(CAST(" + column + " AS BLOB)),0)"
}

// relayLogBytesSQL 返回按 relayLogApproxBytes 同口径计算字节数的 SQL 表达式。
//
// 逐项对应 Go 版：
//
//	len(RequestModelName) + len(RequestEndpoint) + len(RequestPath) +
//	len(RequestAPIKeyName) + len(ChannelName) + len(ActualModelName) +
//	len(RequestContent) + len(UpstreamRequestBody) + len(ResponseContent) + len(Error) +
//	json.Marshal(Attempts) 的长度 + json.Marshal(DebugInfo) 的长度 + 256
func relayLogBytesSQL(hasOctetLength bool) string {
	return relayLogMainBytesExpr("", hasOctetLength)
}

func relayLogMainBytesExpr(prefix string, hasOctetLength bool) string {
	col := func(name string) string { return relayLogColumnBytesSQL(prefix+name, hasOctetLength) }
	// attempts 是 JSON 序列化列，DB 里存的就是序列化后的文本，直接量它即可。
	return "(" + col("request_model_name") +
		" + " + col("request_endpoint") +
		" + " + col("request_path") +
		" + " + col("request_api_key_name") +
		" + " + col("channel_name") +
		" + " + col("actual_model_name") +
		" + " + col("request_content") +
		" + " + col("upstream_request_body") +
		" + " + col("response_content") +
		" + " + col("error") +
		" + " + col("attempts") +
		" + " + col("debug_info") +
		")"
}

// The gate covers one aggregate helper at a time, including maintenance calls.
// Helpers release it before another helper starts; callers never hold it.
var relayLogStorageScanGate = make(chan struct{}, 1)

func relayLogStorageScanContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithTimeout(ctx, relayLogStorageQueryTimeout)
	select {
	case relayLogStorageScanGate <- struct{}{}:
		return ctx, func() { <-relayLogStorageScanGate; cancel() }, nil
	case <-ctx.Done():
		cancel()
		return nil, nil, ctx.Err()
	}
}

const relayLogStoragePageSize = 256

const relayLogStorageMeasureTimeout = 5 * time.Minute

var errLogStorageChanged = errors.New("log storage changed; retry measurement")

var errLogStorageCalculating = errors.New("log storage calculation in progress")

type relayLogStorageMeasurement struct {
	MainBytes, IndexBytes, ChunkBytes, OrphanBytes, Rows, Upper int64
	MeterSerial                                                 int64
	MeterToken                                                  string
	Generation                                                  uint64
}

func relayLogStorageEpoch() (uint64, error) {
	relayLogStorageCache.Lock()
	defer relayLogStorageCache.Unlock()
	if relayLogStorageCache.activeMutations != 0 {
		return 0, errLogStorageChanged
	}
	return relayLogStorageCache.generation, nil
}

var relayLogStorageMutationMu sync.Mutex

func relayLogStorageMutation(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !relayLogStorageMutationMu.TryLock() {
		return nil, errors.New("log storage maintenance is busy; retry later")
	}
	if err := ctx.Err(); err != nil {
		relayLogStorageMutationMu.Unlock()
		return nil, err
	}
	relayLogStorageCache.Lock()
	relayLogStorageCache.activeMutations++
	relayLogStorageCache.generation++
	clear(relayLogStorageCache.entries)
	relayLogStorageCache.Unlock()
	return func() {
		relayLogStorageCache.Lock()
		relayLogStorageCache.activeMutations--
		relayLogStorageCache.generation++
		clear(relayLogStorageCache.entries)
		relayLogStorageCache.Unlock()
		relayLogStorageMutationMu.Unlock()
	}, nil
}

func relayLogIndexBytesSQL(hasOctetLength bool) string {
	return relayLogIndexBytesExpr("", hasOctetLength)
}

func relayLogIndexBytesExpr(prefix string, hasOctetLength bool) string {
	columns := []string{"user_name", "request_api_key_name", "request_model_name", "actual_model_name", "upstream_response_model", "channel_name", "request_endpoint", "request_path", "session_key", "error", "error_code", "request_user_agent"}
	parts := make([]string, 0, len(columns))
	for _, column := range columns {
		parts = append(parts, relayLogColumnBytesSQL(prefix+column, hasOctetLength))
	}
	return "(" + strings.Join(parts, "+") + "+256)"
}

func relayLogStorageHasIndex(ctx context.Context, conn *gorm.DB) (bool, error) {
	if conn.Dialector.Name() == "sqlite" {
		var count int64
		err := conn.WithContext(ctx).Raw("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", relayLogSearchIndexTable).Scan(&count).Error
		return count != 0, err
	}
	return conn.WithContext(ctx).Migrator().HasTable(relayLogSearchIndexTable), ctx.Err()
}

// Each page releases its SQL reader and permit before advancing. The high-water
// ID excludes later inserts; a mutation invalidates the entire result.
func relayLogMeasureStorage(ctx context.Context, conn *gorm.DB, scope *model.RelayLogScope, includeIndex bool) (relayLogStorageMeasurement, error) {
	ctx, cancel := context.WithTimeout(ctx, relayLogStorageMeasureTimeout)
	defer cancel()
	var total relayLogStorageMeasurement
	epoch, err := relayLogStorageEpoch()
	if err != nil {
		return total, err
	}
	total.Generation = epoch
	pageCtx, release, err := relayLogStorageScanContext(ctx)
	if err != nil {
		return total, err
	}
	hasOctetLength, err := relayLogHasOctetLength(pageCtx, conn)
	if err == nil {
		err = conn.WithContext(pageCtx).Model(&model.RelayLog{}).Select("COALESCE(MAX(id),0)").Scan(&total.Upper).Error
	}
	if err == nil && (scope == nil || (scope.UserID == 0 && scope.APIKeyID == 0 &&
		scope.Endpoint == "" && scope.Provider == "" && scope.Model == "" && scope.RequestSource == "" &&
		scope.Severity == "" && !scope.RetriedOnly && !scope.HideModelTest &&
		scope.UpstreamModelMismatch == nil && strings.TrimSpace(scope.Search) == "")) {
		total.ChunkBytes, err = relayLogStoredChunkBytes(pageCtx, conn)
	}
	hasIndex := false
	if err == nil && includeIndex {
		hasIndex, err = relayLogStorageHasIndex(pageCtx, conn)
	}
	var indexUpper int64
	if err == nil && hasIndex {
		err = conn.WithContext(pageCtx).Table(relayLogSearchIndexTable).Select("COALESCE(MAX(id),0)").Scan(&indexUpper).Error
	}
	release()
	if err != nil {
		return relayLogStorageMeasurement{}, err
	}
	mainSQL, indexSQL := relayLogBytesSQL(hasOctetLength), relayLogIndexBytesSQL(hasOctetLength)
	for _, table := range []string{"relay_logs", relayLogSearchIndexTable} {
		if table == relayLogSearchIndexTable && !hasIndex {
			continue
		}
		upper := total.Upper
		if table == relayLogSearchIndexTable {
			upper = indexUpper
		}
		for cursor := int64(0); cursor < upper; {
			current, err := relayLogStorageEpoch()
			if err != nil || current != epoch {
				return relayLogStorageMeasurement{}, errLogStorageChanged
			}
			pageCtx, release, err := relayLogStorageScanContext(ctx)
			if err != nil {
				return relayLogStorageMeasurement{}, err
			}
			var end int64
			window := conn.WithContext(pageCtx).Table(table).Select("id").Where("id > ? AND id <= ?", cursor, upper).Order("id ASC").Limit(relayLogStoragePageSize)
			err = conn.WithContext(pageCtx).Table("(?) AS page_ids", window).Select("COALESCE(MAX(id),0)").Scan(&end).Error
			var page struct{ Bytes, Rows, Orphan int64 }
			if err == nil && end != 0 {
				query := conn.WithContext(pageCtx).Table(table).Where("id > ? AND id <= ?", cursor, end)
				if table == "relay_logs" {
					query = relayLogApplyScopeRaw(query.Model(&model.RelayLog{}), scope, relayLogSeveritySQLHybrid)
					if scope != nil && strings.TrimSpace(scope.Search) != "" {
						query = relayLogApplySearchOnMainTable(query, strings.TrimSpace(scope.Search), scope.UserProjection)
					}
					err = query.Select("COALESCE(SUM(" + mainSQL + "+256),0) AS bytes, COUNT(*) AS rows").Scan(&page).Error
				} else {
					query = query.Where("id <= ? OR NOT EXISTS (SELECT 1 FROM relay_logs WHERE relay_logs.id = relay_log_search.id)", total.Upper)
					err = query.Select("COALESCE(SUM(" + indexSQL + "),0) AS bytes, COALESCE(SUM(CASE WHEN NOT EXISTS (SELECT 1 FROM relay_logs WHERE relay_logs.id = relay_log_search.id) THEN " + indexSQL + " ELSE 0 END),0) AS orphan").Scan(&page).Error
				}
			}
			release()
			if err != nil {
				return relayLogStorageMeasurement{}, err
			}
			if end == 0 {
				break
			}
			if table == "relay_logs" {
				total.MainBytes += page.Bytes
				total.Rows += page.Rows
			} else {
				total.IndexBytes += page.Bytes
				total.OrphanBytes += page.Orphan
			}
			cursor = end
		}
	}
	current, err := relayLogStorageEpoch()
	if err != nil || current != epoch {
		return relayLogStorageMeasurement{}, errLogStorageChanged
	}
	return total, nil
}

func relayLogStoredBytes(ctx context.Context, scope *model.RelayLogScope) (int64, int64, error) {
	// Manual cleanup reports main+chunk (not projection) both before and after.
	reader := db.GetReadDB()
	result, err := relayLogMeasureForCache(ctx, reader, scope, scope == nil && db.IsSQLite(reader))
	return result.MainBytes + result.ChunkBytes, result.Rows, err
}

func relayLogSearchIndexBytes(ctx context.Context) (int64, error) {
	result, err := relayLogMeasureForCache(ctx, db.GetReadDB(), nil, true)
	return result.IndexBytes, err
}
