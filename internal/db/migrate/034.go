package migrate

import (
	"github.com/zhizhishu/octopus/internal/utils/log"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{Version: 34, Up: migrateRelayLogUsageCoverIndex, AlwaysRun: true})
}

// Reports need a handful of counters and dimensions, not the request and response
// bodies stored on the same SQLite rows. Put time first for the bounded range scan.
// Other dialects keep their existing plans. A missing index affects speed only.
func migrateRelayLogUsageCoverIndex(db *gorm.DB) error {
	if db.Dialector.Name() == "sqlite" {
		if err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_relay_logs_usage_cover ON relay_logs(
			time, user_id, api_key_id, request_model_name, actual_model_name, billing_model,
			user_name, request_api_key_name, severity, error_strategy,
			input_tokens, output_tokens, cache_hit_tokens, cache_write_tokens, cache_input_tokens,
			cost, final_input_cost, final_output_cost, final_cache_read_cost, final_cache_write_cost, use_time
		)`).Error; err != nil {
			log.Warnf("migration 034: optional SQLite usage index unavailable; using existing query path: %v", err)
		}
	}
	return nil
}
