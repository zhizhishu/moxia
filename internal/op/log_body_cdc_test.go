package op

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// Always use a private file; these tests never honor an external DB test DSN.
func relayBodyTestDB(t *testing.T) context.Context {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "log-bodies.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return context.Background()
}

func relayBodyCount(t *testing.T, m any) int64 {
	t.Helper()
	var n int64
	if err := db.GetReadDB().Model(m).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func relayBodyTestSave(t *testing.T, ctx context.Context, plain []model.RelayLog) []model.RelayLog {
	t.Helper()
	rows, chunks, refs := relayLogPrepareBatchBodies(plain, 1)
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if err := tx.CreateInBatches(&rows, 4).Error; err != nil {
			return err
		}
		return relayLogPersistBodyChunksTx(tx, chunks, refs)
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestRelayBodyFortyGrowingContexts(t *testing.T) {
	ctx := relayBodyTestDB(t)
	// Deterministic, distinct tool messages in an append-only conversation.
	var history strings.Builder
	for turn := 0; history.Len() < 126*1024; turn++ {
		fmt.Fprintf(&history, "{\"role\":\"tool\",\"path\":\"internal/op/file-%05d.go\",\"line\":%d,\"result\":\"read completed\"}\n", turn, turn*13)
	}
	content := history.String()
	var original []model.RelayLog
	var plainBytes, inline int64
	for i := range 40 {
		n := (48 + 2*i) * 1024
		row := model.RelayLog{ID: int64(i + 1), RequestContent: "REQ:" + content[:n-4],
			UpstreamRequestBody: "UP:" + content[:n-3], ResponseContent: "ANS:" + content[:n-4]}
		original = append(original, row)
		plainBytes += int64(3 * n)
	}
	rows := relayBodyTestSave(t, ctx, original)
	for i := range rows {
		for _, f := range relayBodyFields(&rows[i]) {
			if !relayBodyCandidate(*f) {
				t.Fatalf("row %d was not externalized", i)
			}
			inline += int64(len(*f))
		}
	}
	chunkBytes, err := relayLogStoredChunkBytes(ctx, db.GetReadDB())
	if err != nil || chunkBytes <= 0 || (inline+chunkBytes)*10 >= plainBytes {
		t.Fatalf("inline=%d chunks=%d original=%d err=%v", inline, chunkBytes, plainBytes, err)
	}
	var loaded []model.RelayLog
	if err := db.GetReadDB().Order("id").Find(&loaded).Error; err != nil {
		t.Fatal(err)
	}
	if len(loaded) != len(original) {
		t.Fatalf("loaded %d rows", len(loaded))
	}
	if err := RelayLogHydrateBodies(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	for i := range original {
		a, b := original[i], loaded[i]
		if relayBodyCandidate(a.RequestContent) || a.ID != b.ID || a.RequestContent != b.RequestContent ||
			a.UpstreamRequestBody != b.UpstreamRequestBody || a.ResponseContent != b.ResponseContent {
			t.Fatalf("round %d: round-trip differs or input mutated", i+1)
		}
	}
}

func TestRelayBodyShortAndLiteralRemainInline(t *testing.T) {
	ctx := relayBodyTestDB(t)
	row := model.RelayLog{ID: 1, RequestContent: strings.Repeat("s", RelayLogBodyChunkThreshold-1),
		ResponseContent: RelayLogBodySentinelPrefix + "literal user text"}
	rows := relayBodyTestSave(t, ctx, []model.RelayLog{row})
	if n := relayBodyCount(t, &model.RelayLogBodyChunk{}); n != 0 {
		t.Fatalf("short/literal values created %d chunks", n)
	}
	if err := RelayLogHydrateBodies(ctx, rows); err != nil || rows[0].RequestContent != row.RequestContent || rows[0].ResponseContent != row.ResponseContent {
		t.Fatalf("inline value changed: %v", err)
	}
	if _, err := RelayLogDecodeBodyText(ctx, RelayLogBodySentinelPrefix+"{broken"); err == nil {
		t.Fatal("accepted malformed manifest")
	}
}

func TestRelayBodyCompactThenSweep(t *testing.T) {
	ctx := relayBodyTestDB(t)
	plain := strings.Repeat("fresh-context/海岸线/", 6000)
	rows := []model.RelayLog{{ID: 1, RequestContent: plain}, {ID: 2, ResponseContent: plain}}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	n, saved, err := RelayLogCompactLegacyBodies(ctx, 16, time.Minute)
	if err != nil || n != 2 || saved <= 0 {
		t.Fatalf("compact=%d saved=%d err=%v", n, saved, err)
	}
	var got []model.RelayLog
	if err := db.GetReadDB().Order("id").Find(&got).Error; err != nil || len(got) != 2 {
		t.Fatalf("reload=%d err=%v", len(got), err)
	}
	if err := RelayLogHydrateBodies(ctx, got); err != nil || got[0].RequestContent != plain || got[1].ResponseContent != plain {
		t.Fatalf("legacy row mismatch: %v", err)
	}
	if err := db.GetDB().Delete(&model.RelayLog{}, 1).Error; err != nil {
		t.Fatal(err)
	}
	if n, _, err := RelayLogSweepOrphanBodyChunks(ctx, 1000); err != nil || n != 0 {
		t.Fatalf("reclaimed shared payloads: %d %v", n, err)
	}
	if err := db.GetDB().Delete(&model.RelayLog{}, 2).Error; err != nil {
		t.Fatal(err)
	}
	bytesBefore, err := relayLogStoredChunkBytes(ctx, db.GetReadDB())
	if err != nil {
		t.Fatal(err)
	}
	count := relayBodyCount(t, &model.RelayLogBodyChunk{})
	n, freed, err := RelayLogSweepOrphanBodyChunks(ctx, 1000)
	if err != nil || int64(n) != count || count == 0 || freed != bytesBefore ||
		relayBodyCount(t, &model.RelayLogBodyChunk{}) != 0 || relayBodyCount(t, &model.RelayLogBodyRef{}) != 0 {
		t.Fatalf("sweep=%d/%d bytes=%d/%d err=%v", n, count, freed, bytesBefore, err)
	}
}

func TestRelayBodyRejectsCorruptAndUnowned(t *testing.T) {
	ctx := relayBodyTestDB(t)
	row := model.RelayLog{ID: 31, RequestContent: strings.Repeat("a", 48000), ResponseContent: strings.Repeat("b", 48000)}
	stored := relayBodyTestSave(t, ctx, []model.RelayLog{row})
	marker := stored[0].RequestContent
	other := model.RelayLog{ID: 32, RequestContent: marker}
	if err := RelayLogHydrateBodyPtr(ctx, &other); err == nil || other.RequestContent != marker {
		t.Fatal("unowned reference was expanded")
	}
	m, err := relayBodyParse(marker)
	if err != nil {
		t.Fatal(err)
	}
	var c model.RelayLogBodyChunk
	if err := db.GetDB().Where("hash = ?", m.Chunks[0]).Take(&c).Error; err != nil {
		t.Fatal(err)
	}
	// Correct encoding and raw length, incorrect bytes: exercise SHA, not CRC.
	bad := []byte(strings.Repeat("x", c.RawSize))
	if err := db.GetDB().Model(&c).Updates(map[string]any{"encoding": 0, "data": bad, "stored_size": len(bad)}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := RelayLogDecodeBodyText(ctx, marker); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected integrity failure: %v", err)
	}
	RelayLogHydrateBodiesBestEffort(ctx, stored)
	if stored[0].RequestContent != marker || stored[0].ResponseContent != row.ResponseContent {
		t.Fatal("best effort failed to isolate the damaged field")
	}
	if err := db.GetDB().Where("hash = ?", c.Hash).Delete(&model.RelayLogBodyChunk{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := RelayLogDecodeBodyText(ctx, marker); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("expected missing chunk: %v", err)
	}
}

func TestRelayBodyCompactionSkipsStaleSnapshots(t *testing.T) {
	ctx := relayBodyTestDB(t)
	long := strings.Repeat("p", RelayLogBodyChunkThreshold)
	old := []model.RelayLog{{ID: 41, RequestContent: long}, {ID: 42, RequestContent: long}}
	if err := db.GetDB().Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	next, chunks, refs := relayLogPrepareBatchBodies(old, 123)
	if err := db.GetDB().Model(&model.RelayLog{}).Where("id = ?", old[0].ID).UpdateColumn("request_content", strings.ToUpper(long)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Delete(&model.RelayLog{}, old[1].ID).Error; err != nil {
		t.Fatal(err)
	}
	n, b, err := relayBodyCompactBatch(ctx, old, next, chunks, refs)
	if n != 0 || b != 0 || err != nil || relayBodyCount(t, &model.RelayLogBodyRef{}) != 0 || relayBodyCount(t, &model.RelayLogBodyChunk{}) != 0 {
		t.Fatalf("stale batch wrote data: rows=%d bytes=%d err=%v", n, b, err)
	}
	var row model.RelayLog
	if err := db.GetReadDB().First(&row, old[0].ID).Error; err != nil || row.RequestContent != strings.ToUpper(long) {
		t.Fatalf("new value lost: %v", err)
	}
}
