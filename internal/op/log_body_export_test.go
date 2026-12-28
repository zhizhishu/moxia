package op

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/logimage"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestRelayLogExportHydratesCompactedLongLegacyBody(t *testing.T) {
	ctx := setupRelayLogTest(t)
	admin := model.User{Username: "long-body-export-admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	if err := db.GetDB().Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	viewer := RelayLogExportViewer{ActorUserID: admin.ID, IsAdmin: true}

	const marker = "LONG-LEGACY-TAIL-MARKER"
	original := strings.Repeat("long-session-attachment-export/", 36000) + marker
	if len(original) <= 1<<20 {
		t.Fatalf("fixture must exceed one stored column: %d", len(original))
	}
	row := model.RelayLog{
		ID: 9701, Time: 9701, RequestModelName: "long-legacy",
		RequestContent: original, ResponseContent: original,
	}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	compacted, saved, err := RelayLogCompactLegacyBodies(ctx, 16, time.Minute)
	if err != nil || compacted != 1 || saved <= 0 {
		t.Fatalf("compact=%d saved=%d err=%v", compacted, saved, err)
	}
	var storedContent []string
	if err := db.GetReadDB().Model(&model.RelayLog{}).Where("id = ?", row.ID).
		Pluck("request_content", &storedContent).Error; err != nil || len(storedContent) != 1 ||
		!strings.HasPrefix(storedContent[0], RelayLogBodySentinelPrefix) {
		t.Fatalf("legacy row was not externalized: err=%v rows=%d", err, len(storedContent))
	}

	var full bytes.Buffer
	if err := RelayLogStreamExportNDJSON(ctx, &full, nil, nil, 100, &model.RelayLogScope{}, false, viewer); err != nil {
		t.Fatalf("full export: %v", err)
	}
	dec := json.NewDecoder(&full)
	var header RelayLogExportHeader
	if err := dec.Decode(&header); err != nil {
		t.Fatal(err)
	}
	var exported model.RelayLog
	if err := dec.Decode(&exported); err != nil || exported.ID != row.ID ||
		exported.RequestContent != original || exported.ResponseContent != original {
		t.Fatalf("full export lost or truncated the stored original: err=%v got=%d/%d want=%d", err, len(exported.RequestContent), len(exported.ResponseContent), len(original))
	}
	if dec.More() {
		t.Fatal("duplicate export record")
	}

	var summary bytes.Buffer
	if err := RelayLogStreamExportNDJSON(ctx, &summary, nil, nil, 100, &model.RelayLogScope{}, true, viewer); err != nil {
		t.Fatalf("summary export: %v", err)
	}
	if strings.Contains(summary.String(), marker) || strings.Contains(summary.String(), "long-session-attachment-export") {
		t.Fatal("summary export leaked full body content")
	}
}

func TestRelayLogBodyChunkThresholdBoundariesRoundTrip(t *testing.T) {
	ctx := relayBodyTestDB(t)
	sizes := []int{RelayLogBodyChunkThreshold - 1, RelayLogBodyChunkThreshold, RelayLogBodyChunkMax, RelayLogBodyChunkMax + 1}
	rows := make([]model.RelayLog, len(sizes))
	originals := make([]string, len(sizes))
	for i, size := range sizes {
		originals[i] = strings.Repeat(string(rune('a'+i)), size)
		rows[i] = model.RelayLog{ID: int64(200 + i), RequestContent: originals[i]}
	}
	stored := relayBodyTestSave(t, ctx, rows)
	for i, row := range stored {
		wantExternal := sizes[i] >= RelayLogBodyChunkThreshold
		if got := relayBodyCandidate(row.RequestContent); got != wantExternal {
			t.Fatalf("size %d externalized=%v want=%v", sizes[i], got, wantExternal)
		}
	}
	loaded := append([]model.RelayLog(nil), stored...)
	if err := RelayLogHydrateBodies(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	for i := range originals {
		if loaded[i].RequestContent != originals[i] {
			t.Fatalf("size %d round-trip changed: got=%d want=%d", sizes[i], len(loaded[i].RequestContent), len(originals[i]))
		}
	}
}

func TestRelayLogClearReleasesBodyWorkHints(t *testing.T) {
	t.Cleanup(logimage.SetDir(t.TempDir()))
	ctx := relayBodyTestDB(t)
	plain := strings.Repeat("clear-work-hint/", 3000)
	relayBodyTestSave(t, ctx, []model.RelayLog{{ID: 7, UserID: 1, Time: 7, RequestContent: plain}})
	if n := relayBodyCount(t, &model.RelayLogBodyWork{}); n != 0 {
		t.Fatalf("fixture unexpectedly started with %d body work hints", n)
	}
	if err := RelayLogClear(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if relayBodyCount(t, &model.RelayLog{}) != 0 || relayBodyCount(t, &model.RelayLogBodyChunk{}) != 0 ||
		relayBodyCount(t, &model.RelayLogBodyRef{}) != 0 {
		t.Fatal("clear left log rows or body chunks/refs behind")
	}
	if n := relayBodyCount(t, &model.RelayLogBodyWork{}); n != 0 {
		t.Fatalf("clear left %d stale body work hints", n)
	}
}
