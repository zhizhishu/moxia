package op

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/logimage"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm/logger"
)

// Observe intermediate SQL errors too, including any absorbed by retries. Never log SQL or bodies.
type planBBusyObserver struct {
	logger.Interface
	busy       atomic.Int64
	countReads atomic.Bool
	bodyReads  atomic.Int64
}

func (p *planBBusyObserver) Trace(_ context.Context, _ time.Time, fc func() (string, int64), err error) {
	if db.IsBusyError(err) {
		p.busy.Add(1)
	}
	if p.countReads.Load() {
		sql, _ := fc()
		sql = strings.ToLower(sql)
		if strings.HasPrefix(sql, "select") && (strings.Contains(sql, "relay_log_body_chunks") || strings.Contains(sql, "relay_log_body_refs")) {
			p.bodyReads.Add(1)
		}
	}
}

// Repeated synthetic context plus independent high-entropy tails. Each field is about
// 64 KiB, with over 95% shared prefix across turns; the three fields are distinct.
func planBLogs(userID, keyID int, now time.Time) []model.RelayLog {
	rng := rand.New(rand.NewSource(22))
	text := func(n int) string {
		const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return string(b)
	}
	var prefix [3]string
	for i := range prefix {
		prefix[i] = strings.Repeat(text(8*1024), 8)[:61*1024]
	}
	rows := make([]model.RelayLog, 30)
	for i := range rows {
		rows[i] = model.RelayLog{
			ID: int64(i + 1), UserID: userID, APIKeyID: keyID,
			Time:             now.AddDate(0, 0, -3+i/10).Unix() + int64(i%10),
			RequestModelName: "plan-b-model", RequestEndpoint: "chat",
			InputTokens: 100, OutputTokens: 20, Cost: 0.25,
			RequestContent:      fmt.Sprintf(`{"prompt_cache_key":"synthetic","input":"%s%s"}`, prefix[0], text(3*1024)),
			UpstreamRequestBody: fmt.Sprintf(`{"input":"%s%s"}`, prefix[1], text(3*1024)),
			ResponseContent:     fmt.Sprintf(`{"output":"%s%s"}`, prefix[2], text(3*1024)),
		}
	}
	return rows
}
func planBAssertBodies(t *testing.T, rows, want []model.RelayLog) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("body rows: got %d, want %d", len(rows), len(want))
	}
	seen := make(map[int64]bool)
	for _, x := range rows {
		if x.ID < 1 || x.ID > int64(len(want)) || seen[x.ID] {
			t.Fatalf("unexpected or duplicate body id %d", x.ID)
		}
		seen[x.ID] = true
		w := want[x.ID-1]
		if x.RequestContent != w.RequestContent || x.UpstreamRequestBody != w.UpstreamRequestBody || x.ResponseContent != w.ResponseContent {
			t.Fatalf("byte mismatch in bodies for log %d", x.ID)
		}
	}
}
func planBReadViews(t *testing.T, ctx context.Context, actor model.User, keyID int) map[string]model.UserUsageResponse {
	t.Helper()
	out := make(map[string]model.UserUsageResponse)
	for _, span := range []string{UserUsageRange30d, UserUsageRangeAll} {
		user, err := UserUsage(actor.ID, span, ctx)
		if err != nil {
			t.Fatal(err)
		}
		key, err := APIKeyUsage(keyID, span, actor, ctx)
		if err != nil {
			t.Fatal(err)
		}
		for name, view := range map[string]model.UserUsageResponse{"user": user, "key": key} {
			if view.RequestSuccess != 30 || view.RequestFailed != 0 || view.InputTokens != 3000 || view.OutputTokens != 600 || view.TotalCost != 7.5 {
				t.Fatalf("%s/%s totals: requests=%d/%d tokens=%d/%d cost=%v", name, span, view.RequestSuccess, view.RequestFailed, view.InputTokens, view.OutputTokens, view.TotalCost)
			}
			view.Start, view.End = 0, 0 // query clock, not usage
			var active []model.UserUsageDay
			for _, day := range view.Daily {
				if day.Requests == 0 && day.Cost == 0 {
					continue
				}
				if day.Requests != 10 || day.Cost != 2.5 {
					t.Fatalf("%s/%s daily bar: %+v", name, span, day)
				}
				active = append(active, day)
			}
			if len(active) != 3 {
				t.Fatalf("%s/%s active days = %d", name, span, len(active))
			}
			view.Daily = active
			out[name+"/"+span] = view
		}
	}
	return out
}
func TestPlanBEndToEnd(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Cleanup(logimage.SetDir(filepath.Join(dir, "images")))
	if err := db.InitDB("sqlite", filepath.Join(dir, "plan_b.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	actor := model.User{ID: 22061, Username: "plan-b-fixture", Role: model.UserRoleUser, Status: model.UserStatusActive, Balance: 100}
	key := model.APIKey{ID: 22062, UserID: actor.ID, Name: "fixture"}
	must(db.GetDB().WithContext(ctx).Create(&actor).Error)
	must(db.GetDB().WithContext(ctx).Create(&key).Error)
	must(InitCache())
	must(SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"))
	must(RelayLogClear(ctx, nil)) // clear process-local pending state, on this temp DB only
	if db.GetReadDB() == db.GetDB() {
		t.Fatal("file-backed SQLite should have an independent read pool")
	}
	observer := &planBBusyObserver{Interface: logger.Discard}
	db.GetDB().Logger, db.GetReadDB().Logger = observer, observer
	now := time.Now()
	noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, now.Location())
	rows := planBLogs(actor.ID, key.ID, noon)
	start := make(chan struct{})
	errs := make(chan error, len(rows)+40+1)
	var wg sync.WaitGroup
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- fn()
		}()
	}
	for _, row := range rows {
		run(func() error { return RelayLogAdd(ctx, row) })
	}
	for range 40 {
		run(func() error { return UserRecordUsage(actor.ID, 0.25, ctx) })
	}
	run(func() error { return RelayLogSaveDBTask(ctx) })
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		must(err)
	}
	for i := 0; i <= len(rows); i++ {
		must(RelayLogSaveDBTask(ctx))
		health, err := RelayLogQueueHealthGet()
		must(err)
		if health.PendingCount == 0 {
			break
		}
		if i == len(rows) {
			t.Fatal("pending logs did not drain")
		}
	}
	cached, err := UserGet(actor.ID)
	must(err)
	var persisted model.User
	must(db.GetReadDB().WithContext(ctx).First(&persisted, actor.ID).Error)
	if cached.Balance != 90 || persisted.Balance != 90 || UserBillingPendingCount() != 0 {
		t.Fatalf("settlement: cache=%v db=%v pending=%d", cached.Balance, persisted.Balance, UserBillingPendingCount())
	}
	count := func(table any) int64 {
		t.Helper()
		var n int64
		must(db.GetReadDB().WithContext(ctx).Model(table).Count(&n).Error)
		return n
	}
	if count(&model.RelayLog{}) != 30 || count(&model.RelayLogBodyChunk{}) == 0 || count(&model.RelayLogBodyRef{}) < 30 {
		t.Fatal("missing persisted logs, chunks or references")
	}
	var shared []string
	must(db.GetReadDB().WithContext(ctx).Model(&model.RelayLogBodyRef{}).
		Select("hash").Group("hash").Having("COUNT(DISTINCT log_id) = ?", len(rows)).Pluck("hash", &shared).Error)
	if len(shared) == 0 {
		t.Fatal("no chunk was shared across all 30 distinct logs")
	}
	var onDisk []model.RelayLog
	must(db.GetReadDB().WithContext(ctx).Select("id", "request_content", "upstream_request_body", "response_content").Find(&onDisk).Error)
	rawBytes := 0
	var details []model.RelayLog
	for _, row := range onDisk {
		for _, field := range []string{row.RequestContent, row.UpstreamRequestBody, row.ResponseContent} {
			if !strings.HasPrefix(field, RelayLogBodySentinelPrefix) {
				t.Fatalf("expected stored manifest for log %d", row.ID)
			}
		}
		detail, err := RelayLogGetByID(ctx, row.ID, nil)
		must(err)
		details = append(details, *detail)
	}
	for _, row := range rows {
		rawBytes += len(row.RequestContent) + len(row.UpstreamRequestBody) + len(row.ResponseContent)
	}
	planBAssertBodies(t, details, rows)
	storage, err := RelayLogStorageInfo(ctx, nil)
	must(err)
	if storage.StoredBytes <= 0 || storage.StoredBytes*5 >= int64(rawBytes) {
		t.Fatalf("stored accounting=%d raw body bytes=%d", storage.StoredBytes, rawBytes)
	}
	observer.countReads.Store(true)
	restricted := &model.RelayLogScope{UserID: actor.ID, IncludeContent: true, Redact: true}
	redacted, err := RelayLogGetByID(ctx, 1, restricted)
	must(err)
	page, err := RelayLogList(ctx, nil, nil, 1, 2, restricted)
	must(err)
	metadata, err := RelayLogList(ctx, nil, nil, 1, 2, nil)
	must(err)
	if len(page) != 2 || len(metadata) != 2 {
		t.Fatal("missing redacted or metadata page")
	}
	for _, row := range append(append(page, metadata...), *redacted) {
		if row.RequestContent != "" || row.UpstreamRequestBody != "" || row.ResponseContent != "" {
			t.Fatal("redacted/metadata path exposed a body")
		}
	}
	if observer.bodyReads.Load() != 0 {
		t.Fatal("redacted/metadata access queried body storage")
	}
	_, err = RelayLogGetByID(ctx, 1, nil)
	must(err)
	observer.countReads.Store(false)
	if observer.bodyReads.Load() == 0 {
		t.Fatal("body query observer missed an authorized detail read")
	}
	// One available reader makes nested acquisition deterministic in both paging branches.
	pool, err := db.GetReadDB().DB()
	must(err)
	pool.SetMaxOpenConns(1)
	searchCtx, stopSearch := context.WithTimeout(ctx, 5*time.Second)
	for _, size := range []int{2, relayLogTwoPhaseMaxIDs + 1} {
		found, err := RelayLogList(searchCtx, nil, nil, 1, size, &model.RelayLogScope{Search: "plan-b-model"})
		must(err)
		if len(found) != min(size, len(rows)) {
			t.Fatalf("single-reader search size=%d: got %d rows", size, len(found))
		}
	}
	stopSearch()
	pool.SetMaxOpenConns(16)
	busyBeforeExport := observer.busy.Load()
	var ndjson bytes.Buffer
	admin := model.User{Username: "plan-b-export-admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	must(db.GetDB().WithContext(ctx).Create(&admin).Error)
	busyBeforeExportRead := observer.busy.Load()
	viewer := RelayLogExportViewer{ActorUserID: admin.ID, IsAdmin: true}
	must(RelayLogStreamExportNDJSON(ctx, &ndjson, nil, nil, 7, nil, false, viewer))
	busyAfterExport := observer.busy.Load()
	if bytes.Contains(ndjson.Bytes(), []byte(RelayLogBodySentinelPrefix)) {
		t.Fatal("manifest in NDJSON")
	}
	dec := json.NewDecoder(&ndjson)
	var header RelayLogExportHeader
	must(dec.Decode(&header))
	if header.Redacted || !IsRelayLogExportSchema(header.Type) {
		t.Fatal("bad NDJSON header")
	}
	var exported []model.RelayLog
	for {
		var row model.RelayLog
		if err := dec.Decode(&row); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exported = append(exported, row)
	}
	planBAssertBodies(t, exported, rows)
	dump, err := DBExportAll(ctx, true, false)
	must(err)
	data, err := json.Marshal(dump)
	must(err)
	if bytes.Contains(data, []byte(RelayLogBodySentinelPrefix)) {
		t.Fatal("manifest in cold backup JSON")
	}
	var portable model.DBDump
	must(json.Unmarshal(data, &portable))
	planBAssertBodies(t, portable.RelayLogs, rows)
	inputs, err := cacheDiagnosticLogs(ctx)
	must(err)
	if len(inputs) != len(rows) {
		t.Fatal("diagnostics input count mismatch")
	}
	for _, row := range inputs {
		if row.ID < 1 || row.ID > int64(len(rows)) || row.RequestContent != rows[row.ID-1].RequestContent {
			t.Fatalf("diagnostics request bytes differ for log %d", row.ID)
		}
	}
	diagnostics, err := CacheDiagnosticsGet(ctx)
	must(err)
	if diagnostics.Summary.RequestCount != 30 || diagnostics.Summary.PromptCacheKeyRequestCount != 30 || diagnostics.Summary.CacheableRequestCount != 30 {
		t.Fatal("diagnostics did not parse all 30 synthetic JSON requests")
	}
	before := planBReadViews(t, ctx, actor, key.ID)
	must(relayLogDeleteExpiredBefore(ctx, rows[20].Time))
	if count(&model.RelayLog{}) != 10 || count(&model.StatsUsageRollup{}) == 0 || !reflect.DeepEqual(before, planBReadViews(t, ctx, actor, key.ID)) {
		t.Fatal("partial retention changed merged usage views")
	}
	must(relayLogDeleteExpiredBefore(ctx, rows[29].Time+1))
	_, _, err = RelayLogSweepOrphanBodyChunks(ctx, 5000)
	must(err)
	if count(&model.RelayLog{}) != 0 || count(&model.RelayLogBodyRef{}) != 0 || count(&model.RelayLogBodyChunk{}) != 0 || !reflect.DeepEqual(before, planBReadViews(t, ctx, actor, key.ID)) {
		t.Fatal("full retention changed usage or left orphan storage")
	}
	if n := observer.busy.Load(); n != 0 {
		t.Fatalf("observed %d transient SQLite busy/locked errors (before export fixture=%d, fixture insert=%d, export=%d, after export=%d)", n, busyBeforeExport, busyBeforeExportRead-busyBeforeExport, busyAfterExport-busyBeforeExportRead, n-busyAfterExport)
	}
}
