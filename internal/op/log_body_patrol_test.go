package op

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/logimage"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func TestRelayBodyHintRollbackAndRevalidatedSharedHash(t *testing.T) {
	ctx := relayBodyTestDB(t)
	plain := strings.Repeat("shared-fixture/", 4200)
	rows := relayBodyTestSave(t, ctx, []model.RelayLog{{ID: 1, RequestContent: plain}, {ID: 2, ResponseContent: plain}})
	abort := errors.New("synthetic rollback")
	detach := func(fail bool) error {
		return db.WriteTx(ctx, func(tx *gorm.DB) error {
			if err := relayLogDeleteBodyRefsTx(tx, []int64{1}); err != nil {
				return err
			}
			if fail {
				return abort
			}
			return nil
		})
	}
	if err := detach(true); !errors.Is(err, abort) || relayBodyCount(t, &model.RelayLogBodyWork{}) != 0 {
		t.Fatalf("candidate escaped rollback: %v", err)
	}
	one := []model.RelayLog{rows[0]}
	if err := RelayLogHydrateBodies(ctx, one); err != nil || one[0].RequestContent != plain {
		t.Fatalf("rolled-back owner lost body: %v", err)
	}
	if err := detach(false); err != nil || relayBodyCount(t, &model.RelayLogBodyWork{}) == 0 {
		t.Fatalf("committed detach without candidate: %v", err)
	}
	n, b, err := relayBodyDrain(ctx, bodyWorkChunk, 1000)
	if err != nil || n != 0 || b != 0 {
		t.Fatalf("shared candidate swept: %d/%d %v", n, b, err)
	}
	two := []model.RelayLog{rows[1]}
	if err := RelayLogHydrateBodies(ctx, two); err != nil || two[0].ResponseContent != plain {
		t.Fatalf("surviving owner cannot hydrate: %v", err)
	}
}

func TestRelayBodyPatrolResumesAfterRestartAndWraps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "patrol.db")
	open := func() {
		if err := db.InitDB("sqlite", path, false); err != nil {
			t.Fatal(err)
		}
	}
	open()
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	rows := []model.RelayLog{{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4, ResponseContent: strings.Repeat("late", 9000)}}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	patrol := func() {
		if err := relayBodyPatrol(ctx, bodyWorkLegacy, 2, false); err != nil {
			t.Fatal(err)
		}
	}
	cursor := func() model.RelayLogBodyCursor {
		var c model.RelayLogBodyCursor
		if err := db.GetReadDB().Where("kind = ?", bodyWorkLegacy).Take(&c).Error; err != nil {
			t.Fatal(err)
		}
		return c
	}
	check := func(want ...string) {
		keys, err := relayBodyWorkKeys(db.GetReadDB(), bodyWorkLegacy, 10)
		if err != nil || fmt.Sprint(keys) != fmt.Sprint(want) {
			t.Fatalf("keys=%v want=%v err=%v", keys, want, err)
		}
	}
	patrol()
	check()
	if c := cursor(); c.AfterPK != "2" || c.HighPK != "4" {
		t.Fatalf("cursor %+v", c)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	open()
	long := strings.Repeat("late", 9000)
	if err := db.GetDB().Model(&model.RelayLog{}).Where("id = ?", 1).UpdateColumn("request_content", long).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Create(&model.RelayLog{ID: 5, RequestContent: long}).Error; err != nil {
		t.Fatal(err)
	}
	patrol()
	check("4")
	if c := cursor(); c.AfterPK != "" || c.HighPK != "" {
		t.Fatalf("new insert moved frozen ceiling: %+v", c)
	}
	patrol()
	check("1", "4")
	patrol()
	patrol()
	check("1", "4", "5")
	n, _, err := RelayLogCompactLegacyBodies(ctx, 20, time.Minute)
	if err != nil || n != 3 {
		t.Fatalf("compacted %d: %v", n, err)
	}
	var out []model.RelayLog
	if err := db.GetReadDB().Order("id").Find(&out).Error; err != nil {
		t.Fatal(err)
	}
	if err := RelayLogHydrateBodies(ctx, out); err != nil || len(out) != 5 ||
		out[0].RequestContent != long || out[3].ResponseContent != long || out[4].RequestContent != long {
		t.Fatalf("compaction round-trip: %v", err)
	}
}

func TestRelayBodyStaleRefAndHashHintsRecheckOwner(t *testing.T) {
	ctx := relayBodyTestDB(t)
	rows := relayBodyTestSave(t, ctx, []model.RelayLog{{ID: 9, RequestContent: strings.Repeat("owner", 8000)}})
	if err := db.GetDB().Delete(&model.RelayLog{}, 9).Error; err != nil {
		t.Fatal(err)
	}
	if err := relayBodyPatrol(ctx, bodyWorkRef, 10, false); err != nil {
		t.Fatal(err)
	}
	if relayBodyCount(t, &model.RelayLogBodyWork{}) == 0 {
		t.Fatal("orphan reference not discovered")
	}
	// Restore the owner after discovery and before both deletion transactions.
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	n, freed, err := RelayLogSweepOrphanBodyChunks(ctx, 100)
	if err != nil || n != 0 || freed != 0 {
		t.Fatalf("stale hints deleted live data: %d/%d %v", n, freed, err)
	}
	if err := RelayLogHydrateBodies(ctx, rows); err != nil || rows[0].RequestContent != strings.Repeat("owner", 8000) {
		t.Fatalf("body no longer readable by live owner: %v", err)
	}
}

func TestRelayBodyExactSweepDefersOnStaleRefBacklog(t *testing.T) {
	ctx := relayBodyTestDB(t)
	chunk := model.RelayLogBodyChunk{Hash: "shared", StoredSize: 1, RawSize: 1, Data: []byte{1}}
	refs := []model.RelayLogBodyRef{{LogID: 21, Hash: "shared"}, {LogID: 22, Hash: "shared"}}
	if err := db.GetDB().Create(&chunk).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Create(&refs).Error; err != nil {
		t.Fatal(err)
	}
	if n, _, err := relayBodySweepBeforeLiveEviction(ctx, 1); err == nil || n != 0 {
		t.Fatalf("zero freed chunks authorized eviction with stale refs: %d, %v", n, err)
	}
	if n, b, err := relayBodySweepBeforeLiveEviction(ctx, 1); err != nil || n != 1 || b != 129 {
		t.Fatalf("next pass: %d/%d %v", n, b, err)
	}
}

func TestRelayBodyBoundedMissCannotAuthorizeEviction(t *testing.T) {
	ctx := relayBodyTestDB(t)
	if err := db.GetDB().Create(&model.RelayLog{ID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"a", "z"} {
		c := model.RelayLogBodyChunk{Hash: hash, Data: []byte{1}, RawSize: 1, StoredSize: 1}
		if err := db.GetDB().Create(&c).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.GetDB().Create(&model.RelayLogBodyRef{LogID: 1, Hash: "a"}).Error; err != nil {
		t.Fatal(err)
	}
	if n, _, err := RelayLogSweepOrphanBodyChunks(ctx, 1); err != nil || n != 0 {
		t.Fatalf("expected bounded miss: %d %v", n, err)
	}
	if n, b, err := relayBodySweepBeforeLiveEviction(ctx, 10); err != nil || n != 1 || b != 129 {
		t.Fatalf("destructive path must find tail orphan: %d/%d %v", n, b, err)
	}
}

func TestRelayBodyManualScopedClearFindsHistoricalOrphanBeyondPatrol(t *testing.T) {
	t.Cleanup(logimage.SetDir(t.TempDir()))
	ctx := relayBodyTestDB(t)
	logs := []model.RelayLog{{ID: 1, UserID: 1, Time: 1}, {ID: 2, UserID: 2, Time: 1}}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatal(err)
	}
	// All keys in the first bounded chunk window are live and belong to
	// another user. A historical orphan follows that entire window.
	var chunks []model.RelayLogBodyChunk
	var refs []model.RelayLogBodyRef
	for i := 0; i < relayBodyPatrolPage; i++ {
		hash := fmt.Sprintf("%064x", i+1)
		chunks = append(chunks, model.RelayLogBodyChunk{Hash: hash, Data: []byte{1}, RawSize: 1, StoredSize: 1})
		refs = append(refs, model.RelayLogBodyRef{LogID: 1, Hash: hash})
	}
	orphan := strings.Repeat("f", 64)
	chunks = append(chunks, model.RelayLogBodyChunk{Hash: orphan, Data: []byte{1}, RawSize: 1, StoredSize: 1})
	if err := db.GetDB().CreateInBatches(chunks, 50).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().CreateInBatches(refs, 50).Error; err != nil {
		t.Fatal(err)
	}
	if relayBodyCount(t, &model.RelayLogBodyWork{}) != 0 || relayBodyCount(t, &model.RelayLogBodyCursor{}) != 0 {
		t.Fatal("fixture must begin without candidate hints or a prior patrol")
	}
	if err := RelayLogClear(ctx, &model.RelayLogScope{UserID: 2}); err != nil {
		t.Fatal(err)
	}
	var left []model.RelayLog
	if err := db.GetReadDB().Find(&left).Error; err != nil || len(left) != 1 || left[0].ID != 1 {
		t.Fatalf("scoped clear affected wrong owners: %v", err)
	}
	var n int64
	if err := db.GetReadDB().Model(&model.RelayLogBodyChunk{}).Where("hash = ?", orphan).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("manual clear left the historical tail orphan: %d, %v", n, err)
	}
	if relayBodyCount(t, &model.RelayLogBodyChunk{}) != relayBodyPatrolPage ||
		relayBodyCount(t, &model.RelayLogBodyRef{}) != relayBodyPatrolPage {
		t.Fatal("manual clear removed a live owner's chunks or refs")
	}
}
