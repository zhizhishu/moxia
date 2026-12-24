package op

import (
	"context"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// Requests can finish after the administrator has changed the set of keys.
// The old key snapshot is exactly what the in-flight request would carry;
// neither a late success nor an auth failure may republish a deleted key.
func TestChannelKeyLateResultAfterDeleteAndAdd(t *testing.T) {
	for _, tc := range []struct {
		name       string
		lateStatus int
	}{
		{"success", 200},
		{"auth_failure", 401},
		{"rate_limit", 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testChannelKeyLateResult(t, false, tc.lateStatus)
		})
	}
}

// Replacing credential material on the same row is a distinct identity
// even though the numeric ID still exists. Check both stale failure and stale
// success (the latter must not clear the replacement's real quarantine).
func TestChannelKeyLateResultAfterSameIDRotation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		lateStatus int
	}{
		{"success", 200},
		{"auth_failure", 401},
		{"rate_limit", 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testChannelKeyLateResult(t, true, tc.lateStatus)
		})
	}
}

func testChannelKeyLateResult(t *testing.T, rotateSameID bool, lateStatus int) {
	t.Helper()
	ctx := setupChannelImportTest(t)
	channel := model.Channel{
		Name:    "late-result-fixture",
		Enabled: true,
		Keys:    []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-old", Remark: "old"}},
	}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	before, err := ChannelGet(channel.ID, ctx)
	if err != nil || before == nil || len(before.Keys) != 1 {
		t.Fatalf("initial snapshot: %v", err)
	}
	old := before.Keys[0]
	if old.ID == 0 || old.ChannelID != channel.ID || old.ChannelKey != "fixture-old" || !old.Enabled {
		t.Fatal("fixture must have an enabled persisted key")
	}

	newMaterial, newRemark := "fixture-replacement", "replacement"
	req := &model.ChannelUpdateRequest{ID: channel.ID}
	if rotateSameID {
		req.KeysToUpdate = []model.ChannelKeyUpdateRequest{{
			ID: old.ID, ChannelKey: &newMaterial, Remark: &newRemark,
		}}
	} else {
		req.KeysToDelete = []int{old.ID}
		req.KeysToAdd = []model.ChannelKeyAddRequest{{
			Enabled: true, ChannelKey: newMaterial, Remark: newRemark,
		}}
	}
	updated, err := ChannelUpdate(req, ctx)
	if err != nil || updated == nil || len(updated.Keys) != 1 {
		t.Fatalf("actual admin update: %v", err)
	}
	replacement := updated.Keys[0]
	if replacement.ID == 0 || (replacement.ID == old.ID) != rotateSameID ||
		replacement.ChannelID != channel.ID || replacement.ChannelKey != newMaterial ||
		!replacement.Enabled || replacement.Remark != newRemark {
		t.Fatal("admin update did not establish the replacement identity")
	}
	if replacement.TotalCost != 0 || replacement.StatusCode != 0 || replacement.LastUseTimeStamp != 0 {
		t.Fatal("admin identity transition must start with reset runtime counters")
	}
	if !rotateSameID {
		if _, exists := channelKeyCache.Get(old.ID); exists {
			t.Fatal("delete/add fixture did not evict the old key")
		}
	}
	assertLateResultChannelState(t, ctx, replacement, old.ID, !rotateSameID, "after admin update")

	// Give the replacement real observations before a stale reply arrives.
	// The late 200 case uses a current 401 to catch an erroneous self-heal,
	// including loss of first/last auth error timestamps.
	usedAt := time.Now().Unix()
	currentStatus := 200
	if lateStatus == 200 {
		currentStatus = 401
	}
	if err := ChannelKeyRecordUse(replacement, currentStatus, usedAt, 1.25); err != nil {
		t.Fatalf("current key observation: %v", err)
	}
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatalf("flush current observation: %v", err)
	}
	expected, exists := channelKeyCache.Get(replacement.ID)
	if !exists || expected.ID != replacement.ID || expected.ChannelKey != replacement.ChannelKey ||
		expected.TotalCost != 1.25 || expected.StatusCode != currentStatus || expected.LastUseTimeStamp != usedAt {
		t.Fatal("replacement observation was not applied")
	}
	if currentStatus == 401 && (expected.DisabledReason == "" || expected.DisabledAt != usedAt || expected.LastAuthErrorAt != usedAt) {
		t.Fatal("fixture did not establish actual replacement quarantine")
	}
	assertLateResultChannelState(t, ctx, expected, old.ID, !rotateSameID, "before stale response")

	// This is deliberately the OLD snapshot: do not fetch or rewrite the
	// key before reporting the completed upstream request.
	if err := ChannelKeyRecordUse(old, lateStatus, usedAt+1, 8.5); err != nil {
		t.Fatalf("obsolete in-flight response should be safely discarded: %v", err)
	}
	assertLateResultCacheState(t, ctx, expected, old.ID, !rotateSameID, "after stale response")

	// Flushing must neither recreate the old row nor attribute its runtime
	// counters/quarantine to the replacement. No intervening refresh hides
	// an in-memory resurrection from the routing checks.
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatalf("flush after obsolete response: %v", err)
	}
	assertLateResultChannelState(t, ctx, expected, old.ID, !rotateSameID, "after stale flush")

	// A healthy response for the actual replacement still works. Verify the
	// normal relay's key-selection entry, not merely a successful DB update.
	if err := ChannelKeyRecordUse(replacement, 200, usedAt+2, 2.5); err != nil {
		t.Fatalf("replacement recovery: %v", err)
	}
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatalf("flush replacement recovery: %v", err)
	}
	expected.TotalCost = 3.75
	expected.StatusCode = 200
	expected.LastUseTimeStamp = usedAt + 2
	expected.DisabledReason = ""
	expected.DisabledAt = 0
	expected.LastAuthErrorAt = 0
	assertLateResultChannelState(t, ctx, expected, old.ID, !rotateSameID, "after current recovery")
	selected, err := ChannelGet(channel.ID, ctx)
	if err != nil || selected == nil {
		t.Fatalf("read routing snapshot: %v", err)
	}
	keys := selected.GetAvailableChannelKeys()
	if len(keys) != 1 || keys[0] != expected {
		t.Errorf("next relay selection must expose only the current healthy key, got %d candidates", len(keys))
	}
	if key := selected.GetChannelKey(); key != expected {
		t.Error("next auth-header selection did not return the healthy replacement")
	}
}

func assertLateResultCacheState(t *testing.T, ctx context.Context, expected model.ChannelKey, oldID int, deleted bool, stage string) {
	t.Helper()
	if deleted {
		if _, exists := channelKeyCache.Get(oldID); exists {
			t.Errorf("%s: deleted ID %d resurrected in key cache", stage, oldID)
		}
	}
	if actual, exists := channelKeyCache.Get(expected.ID); !exists || actual != expected {
		t.Errorf("%s: replacement key cache lost or changed; status=%d cost=%v timestamp=%d",
			stage, actual.StatusCode, actual.TotalCost, actual.LastUseTimeStamp)
	}
	current, err := ChannelGet(expected.ChannelID, ctx)
	if err != nil || current == nil {
		t.Fatalf("%s: get channel: %v", stage, err)
	}
	if len(current.Keys) != 1 || current.Keys[0] != expected {
		t.Errorf("%s: channel cache has %d keys or incorrect replacement", stage, len(current.Keys))
	}
	if keys := current.GetAllEnabledChannelKeys(); len(keys) != 1 || keys[0] != expected {
		t.Errorf("%s: next dispatch with cooldown bypass has %d keys or wrong replacement", stage, len(keys))
	}
	if keys := current.GetAvailableChannelKeysLastResort(); len(keys) != 1 || keys[0] != expected {
		t.Errorf("%s: last-resort dispatch has %d keys or wrong replacement", stage, len(keys))
	}
	// With a healthy replacement, no cooldown fallback is involved. This
	// checks the next ordinary dispatch immediately after the stale reply.
	if expected.StatusCode == 200 {
		if keys := current.GetAvailableChannelKeys(); len(keys) != 1 || keys[0] != expected {
			t.Errorf("%s: next ordinary dispatch has %d keys or wrong replacement", stage, len(keys))
		}
	}
	list, err := ChannelList(ctx)
	if err != nil {
		t.Fatalf("%s: list channels: %v", stage, err)
	}
	if len(list) != 1 || list[0].ID != expected.ChannelID || len(list[0].Keys) != 1 || list[0].Keys[0] != expected {
		t.Errorf("%s: administrative channel list lost or changed the replacement, or resurrected a deleted row", stage)
	}
}

func assertLateResultChannelState(t *testing.T, ctx context.Context, expected model.ChannelKey, oldID int, deleted bool, stage string) {
	t.Helper()
	assertLateResultCacheState(t, ctx, expected, oldID, deleted, stage)
	var rows []model.ChannelKey
	if err := db.GetDB().WithContext(ctx).Where("channel_id = ?", expected.ChannelID).Find(&rows).Error; err != nil {
		t.Fatalf("%s: read persisted keys: %v", stage, err)
	}
	if len(rows) != 1 || rows[0] != expected {
		t.Errorf("%s: SQL contains %d keys or incorrect runtime/admin state", stage, len(rows))
	}
	if deleted {
		var count int64
		if err := db.GetDB().WithContext(ctx).Model(&model.ChannelKey{}).Where("id = ?", oldID).Count(&count).Error; err != nil || count != 0 {
			t.Errorf("%s: old ID was persisted again: count=%d err=%v", stage, count, err)
		}
	}
}
