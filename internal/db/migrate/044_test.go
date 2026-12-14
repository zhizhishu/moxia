package migrate

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func Test044BackfillsOnlyReferencedOutputImages(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&model.RelayLog{}); err != nil {
		t.Fatal(err)
	}
	// 尚无图片引用表时只建索引。
	if err := migrateRelayLogImageIndexAndBackfill(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasIndex(&model.RelayLog{}, "idx_relay_logs_image_count_time") {
		t.Fatal("missing image_count/time index")
	}
	if err := db.AutoMigrate(&model.RelayLogImage{}); err != nil {
		t.Fatal(err)
	}
	rows := []model.RelayLog{
		{ID: 1, RequestContent: "[image: input]", ResponseContent: "text"},
		{ID: 2, ResponseContent: "[image: a]"},
		{ID: 3, ResponseContent: "[image: a][image: b]"},
		{ID: 4, ResponseContent: "[image: c]", ImageCount: 7},
		{ID: 5, ResponseContent: "[image: unreferenced]"},
	}
	refs := []model.RelayLogImage{{LogID: 1}, {LogID: 2}, {LogID: 3}, {LogID: 3}, {LogID: 4}}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&refs).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateRelayLogImageIndexAndBackfill(db); err != nil {
			t.Fatal(err)
		}
	}
	var got []model.RelayLog
	if err := db.Order("id").Find(&got).Error; err != nil || len(got) != len(rows) {
		t.Fatalf("rows=%d err=%v", len(got), err)
	}
	for i, want := range []int{0, 1, 2, 7, 0} {
		if got[i].ImageCount != want {
			t.Errorf("id=%d count=%d want %d", got[i].ID, got[i].ImageCount, want)
		}
	}
}
