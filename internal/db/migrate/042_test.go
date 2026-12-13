package migrate

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func Test042RemovesOnlyMCPToolSwitches(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&model.Setting{}); err != nil {
		t.Fatal(err)
	}
	rows := []model.Setting{
		{Key: "mcp_tool_generate_enabled", Value: "false"},
		{Key: "mcp_tool_edit_enabled", Value: "true"},
		{Key: model.SettingKeyMCPEnabled, Value: "true"},
		{Key: model.SettingKeyMCPDefaultModel, Value: "demo"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := removeMCPToolSwitches(db); err != nil {
			t.Fatal(err)
		}
	}
	var remaining []model.Setting
	if err := db.Find(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	got := map[model.SettingKey]string{}
	for _, row := range remaining {
		got[row.Key] = row.Value
	}
	if len(got) != 2 || got[model.SettingKeyMCPEnabled] != "true" || got[model.SettingKeyMCPDefaultModel] != "demo" {
		t.Fatalf("settings after 042: %v", got)
	}
}
