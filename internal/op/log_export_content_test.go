package op

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// include_content=1 是管理员排障的主力功能：导出**完整**请求/响应正文。
//
// 回归背景：RelayLogList 无条件调 RelayLogOmitContent 清空 request_content /
// response_content，且 DB 查询时压根没取这两列。于是"完整导出"出来的 NDJSON 里
// 正文恒为 ""。排障人拿着空正文，会把一条真实的换后端/截断事故判成
// "客户端发的是空请求"或"上游没返回正文"——方向从一开始就是错的。
//
// 这条测试同时钉住两侧：要正文时真的有，要摘要时真的没有（摘要不能顺带泄露）。
func TestRelayLogExportIncludesContentWhenRequested(t *testing.T) {
	ctx := setupRelayLogTest(t)
	admin := model.User{Username: "content-export-admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	if err := db.GetDB().Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	viewer := RelayLogExportViewer{ActorUserID: admin.ID, IsAdmin: true}

	const reqBody = `{"model":"kimi-k3","messages":[{"role":"user","content":"SECRET_PROMPT_MARKER"}]}`
	const respBody = `{"choices":[{"message":{"content":"SECRET_REPLY_MARKER"}}]}`

	logs := []model.RelayLog{
		{
			ID: 9801, Time: 9801, RequestModelName: "kimi-k3", ChannelName: "primary", UserID: 1,
			RequestContent:  reqBody,
			ResponseContent: respBody,
		},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	// ---- 场景 A：完整导出（userSummary=false）→ 正文必须存在 ----
	var full bytes.Buffer
	if err := RelayLogStreamExportNDJSON(ctx, &full, nil, nil, 100, &model.RelayLogScope{}, false, viewer); err != nil {
		t.Fatalf("export full: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(full.String()), "\n")
	if len(lines) < 2 {
		t.Fatalf("导出只有 %d 行，期望 header + 至少一条记录: %q", len(lines), full.String())
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &row); err != nil {
		t.Fatalf("解析导出记录失败: %v (raw=%q)", err, lines[1])
	}
	gotReq, _ := row["request_content"].(string)
	gotResp, _ := row["response_content"].(string)
	if !strings.Contains(gotReq, "SECRET_PROMPT_MARKER") {
		t.Errorf("request_content 里没有原始正文（got=%q）：include_content=1 承诺的完整正文是空的，"+
			"排障人会把真实事故误判成客户端发了空请求", gotReq)
	}
	if !strings.Contains(gotResp, "SECRET_REPLY_MARKER") {
		t.Errorf("response_content 里没有原始正文（got=%q）", gotResp)
	}

	// ---- 场景 B：摘要导出（userSummary=true）→ 正文必须被清掉 ----
	var summary bytes.Buffer
	if err := RelayLogStreamExportNDJSON(ctx, &summary, nil, nil, 100, &model.RelayLogScope{}, true, viewer); err != nil {
		t.Fatalf("export summary: %v", err)
	}
	if strings.Contains(summary.String(), "SECRET_PROMPT_MARKER") ||
		strings.Contains(summary.String(), "SECRET_REPLY_MARKER") {
		t.Error("摘要导出里泄露了完整正文")
	}
}

func TestRelayLogExportRetainsOutOfOrderDocuments(t *testing.T) {
	ctx := setupRelayLogTest(t)
	admin := model.User{Username: "fixture-export-order", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	if err := db.GetDB().Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	viewer := RelayLogExportViewer{ActorUserID: admin.ID, IsAdmin: true}
	// The ingress ID can precede a wait, even though the recorded start is later.
	doc := strings.Repeat("long-error-", 13000) + "tail-marker"
	for _, v := range []struct{ id, timestamp int64 }{{200, 100}, {100, 200}} {
		row := model.RelayLog{ID: v.id, Time: v.timestamp, UserID: admin.ID, DebugInfo: &model.RelayLogDebugInfo{
			Calls: []model.RelayLogDebugCall{{Status: 503, ErrorBody: doc}},
		}}
		if err := RelayLogAdd(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, flush := range []bool{false, true} {
		if flush {
			if err := relayLogFlushToDB(ctx); err != nil {
				t.Fatal(err)
			}
		}
		var buf bytes.Buffer
		if err := RelayLogStreamExportNDJSON(ctx, &buf, nil, nil, 1, nil, false, viewer); err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(&buf)
		var header RelayLogExportHeader
		if err := dec.Decode(&header); err != nil {
			t.Fatal(err)
		}
		for _, id := range []int64{100, 200} {
			var row model.RelayLog
			if err := dec.Decode(&row); err != nil || row.ID != id || row.DebugInfo == nil || len(row.DebugInfo.Calls) != 1 || row.DebugInfo.Calls[0].ErrorBody != doc {
				t.Fatalf("flush=%v: missing, reordered or truncated id=%d (got %d, err=%v)", flush, id, row.ID, err)
			}
		}
		if dec.More() {
			t.Fatal("duplicate export record")
		}
	}
}

// 列表页（默认 scope）仍然不能把正文取出来：一次几千行 × 几十 KB 会吃光内存，
// 而且列表根本不显示正文。这条防的是"修导出时顺手把列表也打开了"。
func TestRelayLogListStillOmitsContentByDefault(t *testing.T) {
	ctx := setupRelayLogTest(t)

	logs := []model.RelayLog{{
		ID: 9901, Time: 9901, RequestModelName: "kimi-k3", ChannelName: "primary", UserID: 1,
		RequestContent:  `{"marker":"LIST_SHOULD_NOT_CARRY_THIS"}`,
		ResponseContent: `{"marker":"LIST_SHOULD_NOT_CARRY_THIS"}`,
	}}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := RelayLogList(ctx, nil, nil, 1, 10, &model.RelayLogScope{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d logs, want 1", len(got))
	}
	if got[0].RequestContent != "" || got[0].ResponseContent != "" {
		t.Fatalf("列表默认把正文带出来了（req=%q resp=%q）：几千行 × 几十 KB 会吃光内存",
			got[0].RequestContent, got[0].ResponseContent)
	}
}

// NDJSON 导出文件首行的 _export 标识改名成 moxia.relay_log，但**文件结构没变**：
// 旧文件仍然是同一份可解析的日志导出，所以读侧必须两边都认。只认新标识等于让
// 改名前的备份导不回来；只认旧标识等于新的导出没人认。
func TestRelayLogExportSchemaAcceptsBothSpellings(t *testing.T) {
	if RelayLogExportSchemaMoxia != "moxia.relay_log" {
		t.Fatalf("current export schema literal changed: %q", RelayLogExportSchemaMoxia)
	}
	if RelayLogExportSchemaLegacyOctopus != "octopus.relay_log" {
		t.Fatalf("legacy export schema literal changed: %q", RelayLogExportSchemaLegacyOctopus)
	}
	for _, schema := range []string{RelayLogExportSchemaMoxia, RelayLogExportSchemaLegacyOctopus, " moxia.relay_log "} {
		if !IsRelayLogExportSchema(schema) {
			t.Fatalf("IsRelayLogExportSchema(%q) = false, want true", schema)
		}
	}
	for _, schema := range []string{"", "relay_log", "moxia.relay_logs", "octopus.relay"} {
		if IsRelayLogExportSchema(schema) {
			t.Fatalf("IsRelayLogExportSchema(%q) = true, want false", schema)
		}
	}
}

func TestRelayLogExportAuthorizationUsesReadPool(t *testing.T) {
	// Explicit SQLite fixture: the read-pool contract is file-backed WAL specific.
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "export_auth_pool.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(settingRefreshCache(ctx))
	must(RelayLogClear(ctx, nil))
	must(SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"))
	admin := model.User{Username: "read-pool-export-admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	must(db.GetDB().WithContext(ctx).Create(&admin).Error)
	rows := []model.RelayLog{
		{ID: 8701, Time: 8701, RequestModelName: "EXPORT_AUTH_POOL_FIRST", RequestContent: "AUTH_POOL_BODY_1"},
		{ID: 8702, Time: 8702, RequestModelName: "EXPORT_AUTH_POOL_SECOND", RequestContent: "AUTH_POOL_BODY_2"},
	}
	must(db.GetDB().WithContext(ctx).Create(&rows).Error)

	writer, err := db.GetDB().DB()
	must(err)
	reader, err := db.GetReadDB().DB()
	must(err)
	if reader == writer {
		t.Fatal("file-backed SQLite needs a distinct reader")
	}
	writer.SetMaxOpenConns(1)
	reader.SetMaxOpenConns(1)
	observer := &planBBusyObserver{Interface: logger.Discard}
	db.GetDB().Logger, db.GetReadDB().Logger = observer, observer
	viewer := RelayLogExportViewer{ActorUserID: admin.ID, IsAdmin: true}
	var exported bytes.Buffer
	// Pin the sole writer connection with an uncommitted role change. All
	// pagination and delivery checks must still use fresh committed reads.
	// The old GetDB() check cannot borrow the occupied writer connection.
	must(db.WriteTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Model(&model.User{}).Where("id = ?", admin.ID).
			Update("role", model.UserRoleUser).Error; err != nil {
			return err
		}
		return RelayLogStreamExportNDJSON(ctx, &exported, nil, nil, 1, nil, false, viewer)
	}))
	lines := strings.Split(strings.TrimSpace(exported.String()), "\n")
	if len(lines) != 3 || !strings.Contains(exported.String(), "AUTH_POOL_BODY_1") ||
		!strings.Contains(exported.String(), "AUTH_POOL_BODY_2") {
		t.Fatalf("authorized two-page export incomplete: %s", exported.String())
	}
	// The transaction is now committed. No old snapshot or userCache may
	// authorize the next delivery, even with the same original viewer.
	var revoked bytes.Buffer
	if err := RelayLogStreamExportNDJSON(ctx, &revoked, nil, nil, 1, nil, false, viewer); err == nil || revoked.Len() != 0 {
		t.Fatalf("committed demotion allowed export: err=%v bytes=%d", err, revoked.Len())
	}
	if n := observer.busy.Load(); n != 0 {
		t.Fatalf("observed %d transient SQLite busy/locked errors", n)
	}
}
