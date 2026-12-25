package op

import (
	"context"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func attachmentTestLog(id int64, userID, apiKeyID int, attachments ...model.RelayLogAttachment) model.RelayLog {
	return model.RelayLog{
		ID:                 id,
		UserID:             userID,
		APIKeyID:           apiKeyID,
		Time:               1700000000,
		RequestModelName:   "m",
		PendingAttachments: attachments,
	}
}

func TestRelayLogAttachmentStatesAndIdempotentResult(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })

	pending := model.RelayLogAttachment{
		LogID: 910001, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	omitted := model.RelayLogAttachment{
		LogID: 910001, Attempt: 1, Field: "request_content", Ordinal: 1,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
		State: model.RelayLogAttachmentStateOmitted, Reason: "queue_full", Kind: "image",
	}
	if err := RelayLogAdd(ctx, attachmentTestLog(910001, 7, 11, pending, omitted)); err != nil {
		t.Fatal(err)
	}
	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := RelayLogAttachmentList(ctx, 910001, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Pending) != 1 || len(view.Omitted) != 1 || len(view.Saved) != 0 {
		t.Fatalf("initial view = %+v", view)
	}
	saved := pending
	saved.State = model.RelayLogAttachmentStateSaved
	saved.Hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	saved.Mime = "image/png"
	saved.Size = 1234
	for i := 0; i < 2; i++ {
		if err := RecordArchiveAttachmentResult(ctx, saved); err != nil {
			t.Fatal(err)
		}
	}
	// A later stale unavailable result must not overwrite saved.
	stale := saved
	stale.State = model.RelayLogAttachmentStateUnavailable
	stale.Reason = "late_failure"
	if err := RecordArchiveAttachmentResult(ctx, stale); err != nil {
		t.Fatal(err)
	}
	view, err = RelayLogAttachmentList(ctx, 910001, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 1 || len(view.Pending) != 0 || len(view.Omitted) != 1 || view.Saved[0].Hash != saved.Hash {
		t.Fatalf("final view = %+v", view)
	}
	savedOnly, err := RelayLogSavedAttachments(ctx, 910001, nil)
	if err != nil || len(savedOnly) != 1 {
		t.Fatalf("saved only = %+v err=%v", savedOnly, err)
	}
	var count int64
	if err := db.GetDB().Model(&model.RelayLogAttachment{}).Where("log_id = ?", 910001).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("attachment rows = %d err=%v", count, err)
	}
	var refs int64
	if err := db.GetDB().Model(&model.RelayLogImage{}).Where("log_id = ? AND hash = ?", 910001, saved.Hash).Count(&refs).Error; err != nil || refs != 1 {
		t.Fatalf("image refs = %d err=%v", refs, err)
	}
	// Wrong owner scope cannot see attachments.
	viewOther, err := RelayLogAttachmentList(ctx, 910001, &model.RelayLogScope{UserID: 8})
	if err != nil || len(viewOther.Saved)+len(viewOther.Pending)+len(viewOther.Omitted) != 0 {
		t.Fatalf("scope leak: %+v err=%v", viewOther, err)
	}
}

func TestRelayLogAttachmentDeletedParentNeverRecreated(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })
	pending := model.RelayLogAttachment{
		LogID: 910002, Attempt: 1, Field: "response_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	if err := RelayLogAdd(ctx, attachmentTestLog(910002, 7, 11, pending)); err != nil {
		t.Fatal(err)
	}
	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Where("id = ?", 910002).Delete(&model.RelayLog{}).Error; err != nil {
		t.Fatal(err)
	}
	saved := pending
	saved.State = model.RelayLogAttachmentStateSaved
	saved.Hash = "abcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcd"
	saved.Mime = "image/png"
	if err := RecordArchiveAttachmentResult(ctx, saved); err != nil {
		t.Fatal(err)
	}
	var logs, rows int64
	if err := db.GetDB().Model(&model.RelayLog{}).Where("id = ?", 910002).Count(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(&model.RelayLogAttachment{}).Where("log_id = ? AND state = ?", 910002, model.RelayLogAttachmentStateSaved).Count(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if logs != 0 || rows != 0 {
		t.Fatalf("deleted parent must not be recreated or gain saved attachment: logs=%d saved=%d", logs, rows)
	}
	// Nonexistent parent likewise creates nothing.
	ghost := pending
	ghost.LogID = 910099
	if err := RecordArchiveAttachmentResult(ctx, ghost); err != nil {
		t.Fatal(err)
	}
	var ghostLogs int64
	_ = db.GetDB().Model(&model.RelayLog{}).Where("id = ?", 910099).Count(&ghostLogs).Error
	if ghostLogs != 0 {
		t.Fatalf("ghost main row created")
	}
}

func TestRelayLogAttachmentOwnerAndPolicyRevocation(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })
	gen := ArchivePolicySnapshot().Generation
	pending := model.RelayLogAttachment{
		LogID: 910003, Attempt: 1, Field: "upstream_request_body", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: gen,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	if err := RelayLogAdd(ctx, attachmentTestLog(910003, 7, 11, pending)); err != nil {
		t.Fatal(err)
	}
	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	mismatch := pending
	mismatch.OwnerAPIKeyID = 99
	mismatch.State = model.RelayLogAttachmentStateSaved
	mismatch.Hash = "1111111111111111111111111111111111111111111111111111111111111111"
	if err := RecordArchiveAttachmentResult(ctx, mismatch); err != nil {
		t.Fatal(err)
	}
	view, err := RelayLogAttachmentList(ctx, 910003, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 0 || len(view.Unavailable) != 1 || view.Unavailable[0].Reason != "owner_mismatch" {
		t.Fatalf("owner mismatch view = %+v", view)
	}
	// Restore pending state then revoke policy; late saved result must become unavailable.
	if err := db.GetDB().Model(&model.RelayLogAttachment{}).
		Where("log_id = ? AND ordinal = 0", 910003).
		Update("state", model.RelayLogAttachmentStatePending).Error; err != nil {
		t.Fatal(err)
	}
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	saved := pending
	saved.State = model.RelayLogAttachmentStateSaved
	saved.Hash = "2222222222222222222222222222222222222222222222222222222222222222"
	if err := RecordArchiveAttachmentResult(ctx, saved); err != nil {
		t.Fatal(err)
	}
	view, err = RelayLogAttachmentList(ctx, 910003, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 0 || len(view.Unavailable) != 1 || view.Unavailable[0].Reason != "policy_changed" {
		t.Fatalf("policy revocation view = %+v", view)
	}
}

func TestRelayLogAttachmentDeferredThenFlush(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })
	pending := model.RelayLogAttachment{
		LogID: 910004, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	// Worker result arrives before the log row reaches the DB/cache.
	saved := pending
	saved.State = model.RelayLogAttachmentStateSaved
	saved.Hash = "3333333333333333333333333333333333333333333333333333333333333333"
	saved.Mime = "image/png"
	if err := RecordArchiveAttachmentResult(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if err := RelayLogAdd(ctx, attachmentTestLog(910004, 7, 11, pending)); err != nil {
		t.Fatal(err)
	}
	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := RelayLogAttachmentList(ctx, 910004, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 1 || len(view.Pending) != 0 || view.Saved[0].Hash != saved.Hash {
		t.Fatalf("deferred result not merged on flush: %+v", view)
	}
}

func TestRelayLogAttachmentExpiredResultNotSaved(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })
	pending := model.RelayLogAttachment{
		LogID: 910006, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	if err := RelayLogAdd(ctx, attachmentTestLog(910006, 7, 11, pending)); err != nil {
		t.Fatal(err)
	}
	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	expired := pending
	expired.State = model.RelayLogAttachmentStateSaved
	expired.Hash = "4444444444444444444444444444444444444444444444444444444444444444"
	expired.Time = time.Now().Add(-48 * time.Hour).Unix()
	if err := RecordArchiveAttachmentResult(ctx, expired); err != nil {
		t.Fatal(err)
	}
	view, err := RelayLogAttachmentList(ctx, 910006, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 0 || len(view.Unavailable) != 1 || view.Unavailable[0].Reason != "expired" {
		t.Fatalf("expired result view = %+v", view)
	}
}

func TestRelayLogAttachmentDeleteCleansRows(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })
	pending := model.RelayLogAttachment{
		LogID: 910005, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	if err := RelayLogAdd(ctx, attachmentTestLog(910005, 7, 11, pending)); err != nil {
		t.Fatal(err)
	}
	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		return relayLogDeleteBatchTx(tx, []int64{910005})
	}); err != nil {
		t.Fatal(err)
	}
	var rows int64
	if err := db.GetDB().Model(&model.RelayLogAttachment{}).Where("log_id = ?", 910005).Count(&rows).Error; err != nil || rows != 0 {
		t.Fatalf("attachment rows after delete = %d err=%v", rows, err)
	}
	_ = context.Background()
}

func resetAttachmentDeferredForTest() {
	relayLogAttachmentDeferredMu.Lock()
	relayLogAttachmentDeferred = make(map[relayLogAttachmentKey]relayLogAttachmentDeferredEntry)
	relayLogAttachmentDeferredCount.Store(0)
	relayLogAttachmentDeferredMu.Unlock()
}

func TestRelayLogAttachmentDeferredEvictionTTLAndStats(t *testing.T) {
	resetAttachmentDeferredForTest()
	prevTTL := relayLogAttachmentDeferredTTL
	relayLogAttachmentDeferredTTL = time.Hour
	t.Cleanup(func() {
		relayLogAttachmentDeferredTTL = prevTTL
		resetAttachmentDeferredForTest()
	})
	before := RelayLogAttachmentDeferredStatsSnapshot()
	for i := 0; i < relayLogAttachmentDeferredMax; i++ {
		deferAttachmentResult(model.RelayLogAttachment{
			LogID: int64(930000 + i), Attempt: 1, Field: "request_content", Ordinal: 0,
			State: model.RelayLogAttachmentStateSaved,
		})
	}
	if st := RelayLogAttachmentDeferredStatsSnapshot(); st.Size != relayLogAttachmentDeferredMax {
		t.Fatalf("deferred size = %d, want %d", st.Size, relayLogAttachmentDeferredMax)
	}
	deferAttachmentResult(model.RelayLogAttachment{
		LogID: 939999, Attempt: 1, Field: "request_content", Ordinal: 0,
		State: model.RelayLogAttachmentStateSaved,
	})
	st := RelayLogAttachmentDeferredStatsSnapshot()
	if st.Size != relayLogAttachmentDeferredMax || st.Evicted <= before.Evicted || st.Rejected <= before.Rejected {
		t.Fatalf("capacity eviction/rejection stats = %+v (before %+v)", st, before)
	}
	// Age every queued entry past TTL, then trigger purge with one new result.
	relayLogAttachmentDeferredMu.Lock()
	for k, e := range relayLogAttachmentDeferred {
		e.queuedAt = time.Now().Add(-2 * relayLogAttachmentDeferredTTL)
		relayLogAttachmentDeferred[k] = e
	}
	relayLogAttachmentDeferredMu.Unlock()
	deferAttachmentResult(model.RelayLogAttachment{
		LogID: 940000, Attempt: 1, Field: "request_content", Ordinal: 0,
		State: model.RelayLogAttachmentStateSaved,
	})
	st = RelayLogAttachmentDeferredStatsSnapshot()
	if st.Size != 1 || st.Expired <= before.Expired {
		t.Fatalf("ttl purge stats = %+v (before %+v)", st, before)
	}
}

func TestRelayLogAttachmentDeferredRechecksPolicyBeforeFlush(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })
	pending := model.RelayLogAttachment{
		LogID: 910007, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: ArchivePolicySnapshot().Generation,
		State: model.RelayLogAttachmentStatePending, Kind: "image",
	}
	saved := pending
	saved.State = model.RelayLogAttachmentStateSaved
	saved.Hash = "5555555555555555555555555555555555555555555555555555555555555555"
	saved.Mime = "image/png"
	if err := RecordArchiveAttachmentResult(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	if err := RelayLogAdd(ctx, attachmentTestLog(910007, 7, 11, pending)); err != nil {
		t.Fatal(err)
	}
	if err := relayLogFlushToDB(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := RelayLogAttachmentList(ctx, 910007, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 0 || len(view.Unavailable) != 1 || view.Unavailable[0].Reason != "policy_changed" {
		t.Fatalf("deferred saved escaped policy recheck: %+v", view)
	}
}

func TestRelayLogBatchNeedsAttachmentProjectionOffFastPath(t *testing.T) {
	setupRelayLogTest(t)
	resetAttachmentDeferredForTest()
	t.Cleanup(resetAttachmentDeferredForTest)
	if relayLogBatchNeedsAttachmentProjection([]model.RelayLog{{ID: 1}}) {
		t.Fatal("plain log batch must skip attachment projection")
	}
	withPending := []model.RelayLog{{ID: 2, PendingAttachments: []model.RelayLogAttachment{{Field: "request_content"}}}}
	if !relayLogBatchNeedsAttachmentProjection(withPending) {
		t.Fatal("in-flight pending attachment must not be skipped")
	}
	deferAttachmentResult(model.RelayLogAttachment{LogID: 3, Attempt: 1, Field: "request_content", Ordinal: 0})
	if relayLogBatchNeedsAttachmentProjection([]model.RelayLog{{ID: 3}}) {
		t.Fatal("archive-off deferred-only batch must skip attachment projection")
	}
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })
	if !relayLogBatchNeedsAttachmentProjection([]model.RelayLog{{ID: 3}}) {
		t.Fatal("archive-on deferred attachment result must not be skipped")
	}
}

func TestRelayLogAttachmentConcurrentUpsertIdempotent(t *testing.T) {
	ctx := setupRelayLogTest(t)
	row := model.RelayLogAttachment{
		LogID: 910008, Attempt: 1, Field: "request_content", Ordinal: 0,
		OwnerUserID: 7, OwnerAPIKeyID: 11, AuthGeneration: 1,
		State: model.RelayLogAttachmentStateSaved,
		Hash:  "6666666666666666666666666666666666666666666666666666666666666666", Mime: "image/png", Size: 10,
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			errs <- db.WriteTx(ctx, func(tx *gorm.DB) error {
				return relayLogAttachmentUpsertTx(tx, row, true)
			})
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent upsert: %v", err)
		}
	}
	var count int64
	if err := db.GetDB().Model(&model.RelayLogAttachment{}).Where("log_id = ?", row.LogID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("concurrent upsert rows = %d err=%v", count, err)
	}
}
