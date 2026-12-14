package migrate

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{Version: 44, Up: migrateRelayLogImageIndexAndBackfill})
}

func migrateRelayLogImageIndexAndBackfill(db *gorm.DB) error {
	m := db.Migrator()
	if !m.HasIndex(&model.RelayLog{}, "idx_relay_logs_image_count_time") {
		if err := db.Exec("CREATE INDEX idx_relay_logs_image_count_time ON relay_logs (image_count, time)").Error; err != nil {
			return err
		}
	}
	if !m.HasTable(&model.RelayLogImage{}) {
		return nil
	}

	// 图片引用表的 log_id 有索引。只按候选主键分批取响应，不读请求正文。
	var ids []int64
	if err := db.Raw("SELECT DISTINCT log_id FROM relay_log_images WHERE log_id > 0").Scan(&ids).Error; err != nil {
		return err
	}
	for i := 0; i < len(ids); i += 100 {
		batch := ids[i:min(i+100, len(ids))]
		var rows []struct {
			ID              int64
			ResponseContent string
		}
		if err := db.Raw("SELECT id, response_content FROM relay_logs WHERE id IN ? AND image_count = 0", batch).Scan(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if count := strings.Count(row.ResponseContent, "[image:"); count > 0 {
				if err := db.Exec("UPDATE relay_logs SET image_count = ? WHERE id = ? AND image_count = 0", count, row.ID).Error; err != nil {
					return err
				}
			}
		}
	}
	return nil
}
