package op

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

// relayLogExportFormatVersion 标记可移植 NDJSON 导出文件的结构版本。
// 跨设备/重新部署导入时可据此判断兼容性。
const relayLogExportFormatVersion = 1

const (
	// RelayLogExportSchemaMoxia 是现行导出文件首行的 _export 标识。
	RelayLogExportSchemaMoxia = "moxia.relay_log"
	// RelayLogExportSchemaLegacyOctopus 是改名前的同一标识。改名不改变文件结构，
	// 所以旧文件仍然可以导入——读侧一律用 IsRelayLogExportSchema 判。
	RelayLogExportSchemaLegacyOctopus = "octopus.relay_log"
)

// IsRelayLogExportSchema 判断一个导出文件首行的 _export 是不是我们能读的日志导出：
// 现行标识与改名前的旧标识都算。只认新标识等于让改名前的备份导不回来。
func IsRelayLogExportSchema(schema string) bool {
	switch strings.TrimSpace(schema) {
	case RelayLogExportSchemaMoxia, RelayLogExportSchemaLegacyOctopus:
		return true
	}
	return false
}

// RelayLogExportHeader 是 NDJSON 导出文件的首行元数据，使导出自描述、便于备份与迁移。
type RelayLogExportHeader struct {
	Type          string `json:"_export"`
	FormatVersion int    `json:"format_version"`
	GeneratedAt   int64  `json:"generated_at"`
	Redacted      bool   `json:"redacted"`
	StartTime     *int   `json:"start_time,omitempty"`
	EndTime       *int   `json:"end_time,omitempty"`
}

// RelayLogExportViewer 绑定发起导出的认证主体；查询中的 user_id 只是筛选对象。
// 导出期间不提升初始权限，管理员失权后终止而不是切换范围继续输出。
type RelayLogExportViewer struct {
	ActorUserID int
	IsAdmin     bool
}

// Check 每次直读主库，避免其他实例撤权后本机 userCache 仍持有旧权限。
func (v RelayLogExportViewer) Check(ctx context.Context, scope *model.RelayLogScope, userSummary bool) error {
	if !v.IsAdmin && (!userSummary || scope == nil || scope.UserID != v.ActorUserID || !scope.Redact || !scope.UserProjection) {
		return errors.New("invalid log export scope")
	}
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	admin, active, err := RelayLogStreamViewerState(check, v.ActorUserID)
	if err != nil || check.Err() != nil || !active || (v.IsAdmin && !admin) {
		return errors.New("log export session revoked")
	}
	return nil
}

type relayLogExportWriter struct {
	ctx         context.Context
	writer      io.Writer
	viewer      RelayLogExportViewer
	scope       *model.RelayLogScope
	userSummary bool
}

// Writer 在编码完成、实际写出每一条记录之前复核权限；分页查询或慢写期间
// 的撤权不会放行下一条已取入内存的记录。
func (v RelayLogExportViewer) Writer(ctx context.Context, w io.Writer, scope *model.RelayLogScope, userSummary bool) io.Writer {
	return &relayLogExportWriter{ctx: ctx, writer: w, viewer: v, scope: scope, userSummary: userSummary}
}

func (w *relayLogExportWriter) Write(p []byte) (int, error) {
	if err := w.viewer.Check(w.ctx, w.scope, w.userSummary); err != nil {
		return 0, err
	}
	return w.writer.Write(p)
}

// RelayLogStreamExportNDJSON 以换行分隔 JSON（NDJSON/JSONL）的形式流式导出日志。
// 首行为自描述的元数据头，其后每行一条完整日志（userSummary 为 true 时写脱敏摘要）。
// 相比单个大 JSON 数组，NDJSON 每行可独立解析，更适合增量备份、跨设备迁移与重新部署后导入。
// 该函数与 RelayLogList 共用同一数据源（内存缓存 + 数据库），分页遍历全部匹配日志。
func RelayLogStreamExportNDJSON(ctx context.Context, w io.Writer, startTime, endTime *int, pageSize int, scope *model.RelayLogScope, userSummary bool, viewer RelayLogExportViewer) error {
	if pageSize < 1 {
		pageSize = 5000
	}
	// Full records can include large upstream failure documents. Keep the
	// streaming export incremental rather than loading 5,000 details at once.
	if !userSummary {
		pageSize = min(pageSize, 32)
	}
	encoder := json.NewEncoder(viewer.Writer(ctx, w, scope, userSummary))
	header := RelayLogExportHeader{
		Type:          RelayLogExportSchemaMoxia,
		FormatVersion: relayLogExportFormatVersion,
		GeneratedAt:   time.Now().Unix(),
		Redacted:      userSummary,
		StartTime:     startTime,
		EndTime:       endTime,
	}
	if err := encoder.Encode(header); err != nil {
		return err
	}
	if flusher, ok := w.(interface{ Flush() }); ok {
		if err := viewer.Check(ctx, scope, userSummary); err != nil {
			return err
		}
		flusher.Flush()
	}

	for page := 1; ; page++ {
		if err := viewer.Check(ctx, scope, userSummary); err != nil {
			return err
		}
		// 非摘要导出（include_content=1，仅管理员）必须真的把那两列取出来，
		// 否则导出的 NDJSON 里正文恒为空，而界面承诺的是"完整正文"。
		// 复制一份 scope 而不是就地把调用方的改掉：RelayLogStreamExportNDJSON
		// 的 scope 可能被上层复用，就地修改会留下隐蔽副作用。
		exportScope := model.RelayLogScope{}
		if scope != nil {
			exportScope = *scope
		}
		exportScope.IncludeContent = !userSummary
		logs, err := RelayLogList(ctx, startTime, endTime, page, pageSize, &exportScope)
		if err != nil {
			return err
		}
		if len(logs) == 0 {
			break
		}
		for _, relayLog := range logs {
			if userSummary {
				if err := encoder.Encode(RelayLogExportSummary(relayLog, exportScope.UserProjection)); err != nil {
					return err
				}
			} else {
				ProjectOperatorLogContent(&relayLog)
				if err := encoder.Encode(relayLog); err != nil {
					return err
				}
			}
		}
		if flusher, ok := w.(interface{ Flush() }); ok {
			if err := viewer.Check(ctx, scope, userSummary); err != nil {
				return err
			}
			flusher.Flush()
		}
		if len(logs) < pageSize {
			break
		}
	}
	return nil
}
