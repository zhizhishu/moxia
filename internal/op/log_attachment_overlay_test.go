package op

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func enableArchiveAttachmentTest(t *testing.T) {
	t.Helper()
	if err := SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })
	resetAttachmentDeferredForTest()
	t.Cleanup(resetAttachmentDeferredForTest)
}

func detailJSONAttachmentView(t *testing.T, full *model.RelayLog) *model.RelayLogAttachmentView {
	t.Helper()
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Attachments *model.RelayLogAttachmentView `json:"attachments"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body.Attachments
}

func TestRelayLogAttachmentCacheHitDetailIncludesDeferredSavedBeforeFlush(t *testing.T) {
	ctx := setupRelayLogTest(t)
	enableArchiveAttachmentTest(t)
	const logID = int64(920101)
	gen := ArchivePolicySnapshot().Generation
	pending := model.RelayLogAttachment{
		LogID: logID, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: gen,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	saved := pending
	saved.State = model.RelayLogAttachmentStateSaved
	saved.Hash = "7777777777777777777777777777777777777777777777777777777777777777"
	saved.Mime = "image/png"
	saved.Size = 2048

	// 复现时序：后台 worker 先完成，父日志随后才进入未 flush 的缓存。
	if err := RecordArchiveAttachmentResult(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if st := RelayLogAttachmentDeferredStatsSnapshot(); st.Size != 1 {
		t.Fatalf("deferred size = %d, want 1", st.Size)
	}
	row := attachmentTestLog(logID, 7, 11, pending)
	row.RequestContent = "body [image pending: attachment]"
	if err := RelayLogAdd(ctx, row); err != nil {
		t.Fatal(err)
	}
	var dbRows int64
	if err := db.GetDB().Model(&model.RelayLogAttachment{}).Where("log_id = ?", logID).Count(&dbRows).Error; err != nil {
		t.Fatal(err)
	}
	if dbRows != 0 {
		t.Fatalf("unflushed parent must have no DB attachment rows, got %d", dbRows)
	}

	full, err := RelayLogGetByID(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if full.Attachments == nil || len(full.Attachments.Saved) != 1 || full.Attachments.Saved[0].Hash != saved.Hash {
		t.Fatalf("cache-hit detail attachments = %+v", full.Attachments)
	}
	for _, summary := range []model.RelayLog{RelayLogRedact(*full), RelayLogOmitContent(*full)} {
		if summary.Attachments != nil || len(summary.PendingAttachments) != 0 || detailJSONAttachmentView(t, &summary) != nil {
			t.Fatal("detail attachments leaked into a restricted or summary view")
		}
	}
	jsonView := detailJSONAttachmentView(t, full)
	if jsonView == nil || len(jsonView.Saved) != 1 || jsonView.Saved[0].Hash != saved.Hash {
		t.Fatalf("cache-hit detail JSON attachments = %+v", jsonView)
	}
	view, err := RelayLogAttachmentList(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 1 || len(view.Pending) != 0 || len(view.Omitted) != 0 || len(view.Unavailable) != 0 {
		t.Fatalf("cache-hit attachment view = %+v", view)
	}
	savedOnly, err := RelayLogSavedAttachments(ctx, logID, nil)
	if err != nil || len(savedOnly) != 1 || savedOnly[0].Hash != saved.Hash {
		t.Fatalf("cache-hit saved attachments = %+v err=%v", savedOnly, err)
	}
	wrongScope, err := RelayLogAttachmentList(ctx, logID, &model.RelayLogScope{UserID: 8})
	if err != nil || len(wrongScope.Saved)+len(wrongScope.Pending)+len(wrongScope.Omitted)+len(wrongScope.Unavailable) != 0 {
		t.Fatalf("wrong scope leaked deferred attachment: %+v err=%v", wrongScope, err)
	}

	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	if st := RelayLogAttachmentDeferredStatsSnapshot(); st.Size != 0 {
		t.Fatalf("deferred entries not acked after flush: %+v", st)
	}
	var stored []model.RelayLogAttachment
	if err := db.GetDB().Where("log_id = ?", logID).Find(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].State != model.RelayLogAttachmentStateSaved || stored[0].Hash != saved.Hash {
		t.Fatalf("stored attachment rows after flush = %+v", stored)
	}
	after, err := RelayLogAttachmentList(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Saved) != 1 || len(after.Pending) != 0 || after.Saved[0].Hash != saved.Hash {
		t.Fatalf("post-flush attachment view = %+v", after)
	}
	afterFull, err := RelayLogGetByID(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	afterJSON := detailJSONAttachmentView(t, afterFull)
	if afterJSON == nil || len(afterJSON.Saved) != 1 || afterJSON.Saved[0].Hash != saved.Hash {
		t.Fatalf("post-flush detail JSON attachments = %+v", afterJSON)
	}
}

func TestRelayLogAttachmentCacheHitOverlayEnforcesChecks(t *testing.T) {
	t.Run("owner mismatch", func(t *testing.T) {
		ctx := setupRelayLogTest(t)
		enableArchiveAttachmentTest(t)
		const logID = int64(920201)
		pending := model.RelayLogAttachment{
			LogID: logID, Attempt: 1, Field: "response_content", Ordinal: 0,
			OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
			State: model.RelayLogAttachmentStatePending, Kind: "image",
		}
		saved := pending
		saved.OwnerAPIKeyID = 99
		saved.State = model.RelayLogAttachmentStateSaved
		saved.Hash = "8888888888888888888888888888888888888888888888888888888888888888"
		if err := RecordArchiveAttachmentResult(ctx, saved); err != nil {
			t.Fatal(err)
		}
		if err := RelayLogAdd(ctx, attachmentTestLog(logID, 7, 11, pending)); err != nil {
			t.Fatal(err)
		}
		full, err := RelayLogGetByID(ctx, logID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if full.Attachments == nil || len(full.Attachments.Saved) != 0 || len(full.Attachments.Unavailable) != 1 ||
			full.Attachments.Unavailable[0].Reason != "owner_mismatch" {
			t.Fatalf("owner mismatch overlay = %+v", full.Attachments)
		}
	})

	t.Run("policy changed", func(t *testing.T) {
		ctx := setupRelayLogTest(t)
		enableArchiveAttachmentTest(t)
		const logID = int64(920202)
		pending := model.RelayLogAttachment{
			LogID: logID, Attempt: 1, Field: "request_content", Ordinal: 0,
			OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
			State: model.RelayLogAttachmentStatePending, Kind: "image",
		}
		saved := pending
		saved.State = model.RelayLogAttachmentStateSaved
		saved.Hash = "9999999999999999999999999999999999999999999999999999999999999999"
		if err := RecordArchiveAttachmentResult(ctx, saved); err != nil {
			t.Fatal(err)
		}
		if err := RelayLogAdd(ctx, attachmentTestLog(logID, 7, 11, pending)); err != nil {
			t.Fatal(err)
		}
		if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
			t.Fatal(err)
		}
		view, err := RelayLogAttachmentList(ctx, logID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Saved) != 0 || len(view.Unavailable) != 1 || view.Unavailable[0].Reason != "policy_changed" {
			t.Fatalf("policy revoked overlay = %+v", view)
		}
	})

	t.Run("expired", func(t *testing.T) {
		ctx := setupRelayLogTest(t)
		enableArchiveAttachmentTest(t)
		const logID = int64(920203)
		pending := model.RelayLogAttachment{
			LogID: logID, Attempt: 1, Field: "request_content", Ordinal: 0,
			OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
			State: model.RelayLogAttachmentStatePending, Kind: "image",
		}
		expired := pending
		expired.State = model.RelayLogAttachmentStateSaved
		expired.Hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		expired.Time = time.Now().Add(-48 * time.Hour).Unix()
		deferAttachmentResult(expired)
		if err := RelayLogAdd(ctx, attachmentTestLog(logID, 7, 11, pending)); err != nil {
			t.Fatal(err)
		}
		view, err := RelayLogAttachmentList(ctx, logID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Saved) != 0 || len(view.Unavailable) != 1 || view.Unavailable[0].Reason != "expired" {
			t.Fatalf("expired overlay = %+v", view)
		}
	})

	t.Run("deleted parent", func(t *testing.T) {
		ctx := setupRelayLogTest(t)
		enableArchiveAttachmentTest(t)
		const logID = int64(920204)
		deferAttachmentResult(model.RelayLogAttachment{
			LogID: logID, Attempt: 1, Field: "request_content", Ordinal: 0,
			OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
			State: model.RelayLogAttachmentStateSaved,
			Hash:  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		})
		view, err := loadRelayLogDetailAttachments(ctx, logID)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) != 0 {
			t.Fatalf("deleted parent surfaced deferred attachment: %+v", view)
		}
		list, err := RelayLogAttachmentList(ctx, logID, nil)
		if err != nil || len(list.Saved)+len(list.Pending)+len(list.Omitted)+len(list.Unavailable) != 0 {
			t.Fatalf("deleted parent list = %+v err=%v", list, err)
		}
	})
}

func TestRelayLogAttachmentOverlayDedupesAndMatchesFlushUpsert(t *testing.T) {
	ctx := setupRelayLogTest(t)
	enableArchiveAttachmentTest(t)
	const logID = int64(920301)
	gen := ArchivePolicySnapshot().Generation
	pending := model.RelayLogAttachment{
		LogID: logID, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: gen,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	if err := RelayLogAdd(ctx, attachmentTestLog(logID, 7, 11, pending)); err != nil {
		t.Fatal(err)
	}
	dbSaved := pending
	dbSaved.State = model.RelayLogAttachmentStateSaved
	dbSaved.Hash = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	dbSaved.Mime = "image/png"
	dbSaved.Time = time.Now().Unix()
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		return relayLogAttachmentUpsertTx(tx, dbSaved, true)
	}); err != nil {
		t.Fatal(err)
	}

	// 非 saved 的 deferred 结果不能覆盖 DB 里已有的 saved。
	lateFailure := pending
	lateFailure.State = model.RelayLogAttachmentStateUnavailable
	lateFailure.Reason = "late_failure"
	deferAttachmentResult(lateFailure)
	view, err := RelayLogAttachmentList(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 1 || len(view.Unavailable) != 0 || view.Saved[0].Hash != dbSaved.Hash {
		t.Fatalf("DB saved must win over deferred non-saved: %+v", view)
	}
	resetAttachmentDeferredForTest()

	// saved 的 deferred 结果按 upsert 同口径覆盖旧 saved，且只有一行。
	newerSaved := pending
	newerSaved.State = model.RelayLogAttachmentStateSaved
	newerSaved.Hash = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	newerSaved.Mime = "image/png"
	newerSaved.Time = time.Now().Unix()
	deferAttachmentResult(newerSaved)
	view, err = RelayLogAttachmentList(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 1 || view.Saved[0].Hash != newerSaved.Hash {
		t.Fatalf("deferred saved overlay = %+v", view)
	}
	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	if st := RelayLogAttachmentDeferredStatsSnapshot(); st.Size != 0 {
		t.Fatalf("deferred not acked: %+v", st)
	}
	after, err := RelayLogAttachmentList(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Saved) != 1 || after.Saved[0].Hash != newerSaved.Hash {
		t.Fatalf("post-flush dedupe view = %+v", after)
	}
	var rows int64
	if err := db.GetDB().Model(&model.RelayLogAttachment{}).Where("log_id = ?", logID).Count(&rows).Error; err != nil || rows != 1 {
		t.Fatalf("post-flush attachment rows = %d err=%v", rows, err)
	}
}

func TestRelayLogAttachmentAckKeepsNewerDeferredResult(t *testing.T) {
	setupRelayLogTest(t)
	enableArchiveAttachmentTest(t)
	const logID = int64(920401)
	oldRow := model.RelayLogAttachment{
		LogID: logID, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
		State: model.RelayLogAttachmentStateSaved,
		Hash:  "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
	}
	deferAttachmentResult(oldRow)
	snapshot := snapshotDeferredAttachmentResults(map[int64]bool{logID: true})
	if len(snapshot) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	newer := oldRow
	newer.Hash = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	deferAttachmentResult(newer)
	ackDeferredAttachmentResult(snapshot[0])
	if st := RelayLogAttachmentDeferredStatsSnapshot(); st.Size != 1 {
		t.Fatalf("stale ack dropped newer result: %+v", st)
	}
	entries := deferredAttachmentEntriesForLog(logID, time.Now())
	if len(entries) != 1 || entries[0].row.Hash != newer.Hash {
		t.Fatalf("remaining deferred entries = %+v", entries)
	}
	ackDeferredAttachmentResult(entries[0])
	if st := RelayLogAttachmentDeferredStatsSnapshot(); st.Size != 0 {
		t.Fatalf("matching ack did not clear entry: %+v", st)
	}
}
