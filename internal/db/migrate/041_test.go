package migrate

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

type legacyPrice041 struct {
	Name    string `gorm:"primaryKey"`
	Input   float64
	PerCall float64
	Source  string
}

func (legacyPrice041) TableName() string { return "llm_infos" }

func Test041PreservesExistingPrice(t *testing.T) {
	db := new026DB(t)
	row := &legacyPrice041{Name: "test", Input: 2, PerCall: 3, Source: model.LLMSourceManual}
	if err := db.AutoMigrate(row); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateContextRates(db); err != nil {
			t.Fatal(err)
		}
	}
	var got model.LLMInfo
	if err := db.First(&got).Error; err != nil || got.Input != 2 || got.PerCall != 3 || got.Source != model.LLMSourceManual || got.ContextRates != "" || !db.Migrator().HasColumn(&got, "ContextRates") {
		t.Fatalf("price after 041: %+v; %v", got, err)
	}
}
