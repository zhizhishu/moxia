package op

import (
	"context"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// An admin edit, key rotation, and deletion may all race a previously dirty row.
func TestChannelKeyFlushDoesNotOwnAdminFieldsOrResurrectRows(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := model.Channel{Name: "maintenance-key", Enabled: true, Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "test-old"}}}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	if err := channelRefreshCacheByID(ch.ID, ctx); err != nil {
		t.Fatal(err)
	}
	got, err := ChannelGet(ch.ID, ctx)
	if err != nil || got == nil || len(got.Keys) != 1 {
		t.Fatalf("expected one key: %v", err)
	}
	key := got.Keys[0]
	if err := ChannelKeyRecordUse(key, 429, 200, 1.25); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := ChannelKeySaveDB(cancelled); err == nil {
		t.Fatal("canceled flush acknowledged the dirty key")
	}
	q := func() *gorm.DB { return db.GetDB().Model(&model.ChannelKey{}).Where("id = ?", key.ID) }
	if err := q().UpdateColumns(map[string]any{"remark": "admin", "enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatal(err)
	}
	var row model.ChannelKey
	if err := db.GetDB().First(&row, key.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.Remark != "admin" || row.Enabled || row.TotalCost != 1.25 || row.StatusCode != 429 {
		t.Fatalf("unexpected runtime/admin ownership: cost=%v status=%d remark=%q enabled=%v", row.TotalCost, row.StatusCode, row.Remark, row.Enabled)
	}
	if err := q().UpdateColumns(map[string]any{"channel_key": "test-new", "status_code": 0, "enabled": true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := ChannelKeyHardDisable(key, "old identity", 201); err != nil {
		t.Fatal(err)
	}
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().First(&row, key.ID).Error; err != nil || !row.Enabled || row.StatusCode != 0 || row.ChannelKey != "test-new" {
		t.Fatalf("rotated row changed; err=%v", err)
	}
	markChannelKeyDirty(key.ID)
	if err := q().Delete(&model.ChannelKey{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := q().Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("resurrected key; count=%d err=%v", n, err)
	}
}
