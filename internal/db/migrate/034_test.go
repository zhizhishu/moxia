package migrate

import (
	"testing"

	"github.com/zhizhishu/octopus/internal/model"
)

func Test034UsageCoverIndexIdempotent(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&model.RelayLog{}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateRelayLogUsageCoverIndex(db); err != nil {
			t.Fatal(err)
		}
	}
	var columns []struct{ Name string }
	if err := db.Raw(`PRAGMA index_info('idx_relay_logs_usage_cover')`).Scan(&columns).Error; err != nil {
		t.Fatal(err)
	}
	if len(columns) != 21 || columns[0].Name != "time" || columns[20].Name != "use_time" {
		t.Fatalf("unexpected covering index columns: %+v", columns)
	}
}
