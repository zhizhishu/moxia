package op

import (
	"errors"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// For a new row, Create would replace a false switch with the default true.
// Existing rows retain their own switch; never use import to reactivate them.
func createBackupSwitches[T any](tx *gorm.DB, version int, inputs []T, identity func(T) (int, bool), prepare func(*T) error) (int64, error) {
	if len(inputs) == 0 {
		return 0, nil
	}
	prepared := make([]T, len(inputs))
	copy(prepared, inputs)
	for i := range prepared {
		if prepare == nil {
			continue
		}
		if err := prepare(&prepared[i]); err != nil {
			return 0, err
		}
	}
	if version < 4 {
		return createDoNothing(tx, prepared)
	}
	var inserted int64
	for _, input := range prepared {
		id, enabled := identity(input)
		var existing T
		q := tx.Select("id").Where("id = ?", id).Take(&existing)
		if q.Error == nil {
			continue
		}
		if !errors.Is(q.Error, gorm.ErrRecordNotFound) {
			return 0, q.Error
		}
		if err := tx.Omit(clause.Associations).Create(&input).Error; err != nil {
			return 0, err
		}
		if !enabled {
			if err := tx.Model(&input).UpdateColumn("enabled", false).Error; err != nil {
				return 0, err
			}
		}
		inserted++
	}
	return inserted, nil
}

// localChannelGenerationForImport returns the local generation a restored key
// must join. External dumps cannot be trusted for credential generations (and
// JSON drops ChannelKey.CredentialGeneration entirely), so every imported key
// is stamped from the local channel row inside the same transaction.
func localChannelGenerationForImport(tx *gorm.DB, channelID int) (int, error) {
	if channelID <= 0 {
		return 1, nil
	}
	var channel model.Channel
	err := tx.Select("id", "credential_generation").First(&channel, channelID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	if channel.CredentialGeneration <= 0 {
		return 1, nil
	}
	return channel.CredentialGeneration, nil
}
