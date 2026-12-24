package op

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/db/migrate"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func TestRelayLogDiagnosticsRankings(t *testing.T) {
	for _, persist := range []bool{true, false} {
		t.Run(fmt.Sprintf("persist=%t", persist), func(t *testing.T) {
			ctx := setupRelayLogTest(t)
			if err := SettingSetString(model.SettingKeyRelayLogKeepEnabled, strconv.FormatBool(persist)); err != nil {
				t.Fatal(err)
			}
			rows := []model.RelayLog{}
			seed := model.RelayLog{UserID: 4, UserName: "user", APIKeyID: 8, RequestAPIKeyName: "key", ChannelId: 7, ChannelName: "chan", RequestEndpoint: "chat_completions", RequestModelName: "alias", ActualModelName: "gpt-4o", ErrorCode: "timeout", ErrorStatus: 502, Error: "timeout", Severity: model.RelayLogSeverityError, InputTokens: 12, OutputTokens: 3, UseTime: 40, RequestContent: "PRIVATE_REQUEST", ResponseContent: "PRIVATE_RESPONSE"}
			// The winning bucket is spread across more UAs than any pre-limit overfetch.
			for i := 1; i <= 12; i++ {
				l := seed
				l.ID = int64(i)
				l.Time = 100 + l.ID
				l.RequestUserAgent = fmt.Sprintf("UA   %d", i)
				l.TotalAttempts = 3
				rows = append(rows, l)
			}
			rows[0].Severity = model.RelayLogSeverityUnset
			rows[11].RequestUserAgent += " Authorization: Basic UALEAK"
			rows[11].Error = "timeout at https://fixture:pass@example.invalid/path Cookie: sid=VALUE; next=SECRET"
			for i := 13; i <= 20; i++ {
				l := seed
				l.ID = int64(i)
				l.Time = 100 + l.ID
				l.ErrorCode = "unavailable"
				l.RequestUserAgent = "common"
				rows = append(rows, l)
			}
			for i := 21; i <= 23; i++ {
				l := seed
				l.ID = int64(i)
				l.Time = 100 + l.ID
				l.Severity = model.RelayLogSeverityUnset
				l.Error = ""
				l.ErrorCode = ""
				l.ErrorStatus = 0
				if i == 21 {
					l.TotalAttempts = 2
				}
				if i == 23 {
					l.RequestEndpoint = "model_test_probe"
				}
				rows = append(rows, l)
			}
			outside := seed
			outside.ID = 24
			outside.Time = 50
			rows = append(rows, outside)
			// Independent excluded dimension for each filter (the original base rows all match).
			for i := 0; i < 6; i++ {
				l := seed
				l.ID = int64(30 + i)
				l.Time = 124
				switch i {
				case 0:
					l.UserID++
				case 1:
					l.APIKeyID++
				case 2:
					l.ChannelId++
				case 3:
					l.RequestEndpoint = "messages"
				case 4:
					l.ActualModelName = "claude-3"
				case 5:
					l.ActualModelName = "gpt-other"
					l.RequestModelName = "no-alias"
				}
				rows = append(rows, l)
			}
			if persist {
				// Preserve severity=0 in the fixture; production BeforeCreate classifies new rows.
				if err := db.GetDB().Session(&gorm.Session{SkipHooks: true}).Create(&rows).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				relayLogCacheLock.Lock()
				saved := relayLogCache
				relayLogCache = relayRingForTest(rows)
				relayLogCacheLock.Unlock()
				t.Cleanup(func() { relayLogCacheLock.Lock(); relayLogCache = saved; relayLogCacheLock.Unlock() })
			}
			o := RelayLogDiagnosticsOptions{StartTime: 101, EndTime: 124, Limit: 1, UserID: 4, APIKeyID: 8, ChannelID: 7, Endpoint: "chat", Provider: "openai", Model: "alias", HideModelTest: true}
			r, err := RelayLogDiagnostics(ctx, o)
			if err != nil {
				t.Fatal(err)
			}
			if want := (RelayLogDiagnosticsCounts{Total: 22, Success: 1, Warn: 1, Error: 20, Retried: 13}); r.Counts != want {
				t.Fatalf("counts: %+v, want %+v", r.Counts, want)
			}
			if r.GeneratedAt == 0 || r.Window.Seconds != 23 || r.PersistenceEnabled != persist || r.QueueHealth.PersistenceEnabled != persist || r.QueueHealth.PendingCapacity <= 0 || r.Database.Dialect != "sqlite" || !r.Database.Supported || !r.Database.StatsValid || r.Database.FreeRatio == nil || *r.Database.FreeRatio < 0 || *r.Database.FreeRatio > 1 {
				t.Fatalf("bad snapshots: %+v", r)
			}
			if len(r.ErrorBuckets) != 1 || len(r.RetryBuckets) != 1 || len(r.Hotspots) != 1 {
				t.Fatalf("bad ranking sizes: %+v", r)
			}
			e := r.ErrorBuckets[0]
			if e.Count != 12 || e.ErrorCode != "timeout" || e.ErrorStatus != 502 || e.ChannelID != 7 || e.APIKeyID != 8 || e.SampleLogID != 12 || e.FirstTime != 101 || e.LastTime != 112 || e.SampleUserAgent != "UA 12 Authorization: [redacted]" || !strings.Contains(e.SampleError, "timeout") {
				t.Fatalf("error bucket: %+v", e)
			}
			b := r.RetryBuckets[0]
			if b.Count != 13 || b.ErrorCount != 12 || b.AvgAttempts != 2.92 || b.AvgUseTimeMs != 40 || b.SampleLogID != 21 {
				t.Fatalf("retry: %+v", b)
			}
			h := r.Hotspots[0]
			if h.Requests != 22 || h.Errors != 20 || h.Warns != 1 || h.ErrorRate != 0.9091 || h.AvgInputTokens != 12 || h.AvgOutputTokens != 3 || h.AvgUseTimeMs != 40 || h.UserID != 4 {
				t.Fatalf("hotspot: %+v", h)
			}
			encoded, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{"PRIVATE_REQUEST", "PRIVATE_RESPONSE", "request_content", "response_content", "upstream_request_body", "debug_info", "model_audit_report", "\"attempts\"", "fixture:pass", "sid=VALUE", "next=SECRET"} {
				if strings.Contains(string(encoded), bad) {
					t.Fatalf("forbidden report value: %s", bad)
				}
			}
			o.Endpoint = ""
			shown, err := RelayLogDiagnostics(ctx, o)
			if err != nil || shown.Counts.Total != 23 {
				t.Fatalf("hide tests: %d %v", shown.Counts.Total, err)
			}
			o.HideModelTest = false
			shown, err = RelayLogDiagnostics(ctx, o)
			if err != nil || shown.Counts.Total != 24 {
				t.Fatalf("show tests: %d %v", shown.Counts.Total, err)
			}
		})
	}
}

func TestRelayLogDiagnosticsSampleRedaction(t *testing.T) {
	for _, raw := range []string{`{"token":"private-value"}`, `{"api_key": "private-value"}`, `{"password":"private-value"}`, `{"authorization":"Basic private-value"}`, `Authorization: Basic private-value`, `nested {\"password\":\"private-value\"}`} {
		for _, got := range []string{sanitizeDiagnosticError("failure " + raw), normalizeDiagnosticUA("agent " + raw)} {
			if strings.Contains(got, "private-value") || !strings.Contains(got, "[redacted]") {
				t.Fatalf("structured credential escaped redaction: %q", got)
			}
		}
	}
	for _, input := range []string{"sk-TESTlongsecret", "Bearer demoBEARER123", "https://example.invalid/?key=AIza" + strings.Repeat("X", 35), "eyJfake.payload.signature", "https://test-user:passwd@example.invalid/path", "Cookie: sid=abc; auth=second", `Set-Cookie: sid="quoted"; auth=second`} {
		out := sanitizeDiagnosticError("upstream\n refused\t" + input)
		if !strings.HasPrefix(out, "upstream refused ") {
			t.Errorf("lost useful reason: %q", out)
		}
		for _, v := range []string{"TESTlongsecret", "demoBEARER123", "AIza", "eyJfake", "test-user", "passwd", "abc", "second", "quoted"} {
			if strings.Contains(out, v) {
				t.Errorf("leaked %q in %q", v, out)
			}
		}
	}
	out := sanitizeDiagnosticError(strings.Repeat("故", 196) + " sk-secretcropped " + strings.Repeat("结", 20))
	if utf8.RuneCountInString(out) != 203 || !strings.HasSuffix(out, "...") || strings.Contains(out, "sk-") {
		t.Errorf("bad truncation: %q", out)
	}
}

func TestRelayLogDiagnosticsHotspotsUsesUsageCoveringIndex(t *testing.T) {
	ctx := setupRelayLogTest(t)
	conn := db.GetDB()
	if err := migrate.EnsureRelayLogUsageCoverIndex(conn); err != nil {
		t.Fatal(err)
	}
	mode := relayLogSeveritySQLModeOf(conn.WithContext(ctx))
	if mode != relayLogSeveritySQLFast {
		t.Fatal("clean database should use the persisted severity")
	}
	o := RelayLogDiagnosticsOptions{StartTime: 1, EndTime: 1000, Limit: 20}
	q := diagnosticHotspotQuery(diagnosticBase(ctx, o, &model.RelayLogScope{}, mode), mode, o.Limit)
	stmt := q.Session(&gorm.Session{DryRun: true}).Find(&[]RelayLogHotspot{}).Statement
	var plan []struct{ Detail string }
	if err := conn.Raw("EXPLAIN QUERY PLAN "+stmt.SQL.String(), stmt.Vars...).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	for _, p := range plan {
		if strings.Contains(p.Detail, "COVERING INDEX idx_relay_logs_usage_cover") {
			return
		}
	}
	t.Fatalf("production hotspot query lost covering index: %v; SQL: %s", plan, stmt.SQL.String())
}
func TestRelayLogDiagnosticsWindow(t *testing.T) {
	ctx := setupRelayLogTest(t)
	r, err := RelayLogDiagnostics(ctx, RelayLogDiagnosticsOptions{})
	if err != nil || r.Window.Seconds != 24*3600 || r.Hotspots == nil || r.ErrorBuckets == nil || r.RetryBuckets == nil {
		t.Fatalf("default report: %+v %v", r, err)
	}
	for _, o := range []RelayLogDiagnosticsOptions{{StartTime: 80, EndTime: 5}, {StartTime: 1, EndTime: 2 + int64(RelayLogDiagnosticsMaxWindow/time.Second)}} {
		if _, err := RelayLogDiagnostics(context.Background(), o); err == nil {
			t.Fatalf("accepted invalid window: %+v", o)
		}
	}
}

func TestRelayLogDiagnosticsFreeRatioUncheckpointedWAL(t *testing.T) {
	ctx := setupRelayLogTest(t)
	conn := db.GetDB()
	pool, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	// Keep all writes on the same connection, so auto-checkpoint cannot fold the
	// new payload pages into the main file before the observation.
	for _, sql := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE diag_ratio_fixture (payload BLOB)", "PRAGMA wal_checkpoint(TRUNCATE)", "INSERT INTO diag_ratio_fixture VALUES(zeroblob(2097152))", "DELETE FROM diag_ratio_fixture"} {
		if err := conn.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	var pages, free, size int64
	for _, x := range []struct {
		sql  string
		dest *int64
	}{{"PRAGMA page_count", &pages}, {"PRAGMA freelist_count", &free}, {"PRAGMA page_size", &size}} {
		if err := conn.Raw(x.sql).Row().Scan(x.dest); err != nil {
			t.Fatal(err)
		}
	}
	r, err := RelayLogDiagnostics(ctx, RelayLogDiagnosticsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	info := r.Database
	if pages <= 0 || free <= 0 || info.MainBytes >= pages*size || info.WALBytes == 0 {
		t.Fatalf("fixture did not create physical/logical WAL discrepancy: pages=%d free=%d info=%+v", pages, free, info)
	}
	if want := round4(float64(free) / float64(pages)); info.FreeRatio == nil || *info.FreeRatio != want {
		t.Fatalf("free ratio=%v want %v", info.FreeRatio, want)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if ratio := diagnosticFreeRatio(canceled, conn); ratio != nil {
		t.Fatalf("failed query should yield unavailable, got %v", *ratio)
	}
}
