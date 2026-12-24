package op

import (
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// For a new row, Create would replace a false switch with the default true.
// Existing rows retain their own switch; never use import to reactivate them.
func createBackupSwitches[T any](tx *gorm.DB, version int, inputs []T, identity func(T) (int, bool)) (int64, error) {
	if version < 4 {
		return createDoNothing(tx, inputs)
	}
	var inserted int64
	for _, input := range inputs {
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
