package op

import (
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestHideModelTestFilterSQLAndMemory(t *testing.T) {
	ctx := setupRelayLogTest(t)
	mcp := "mcp"
	modelTest := "model_test"
	rows := []model.RelayLog{
		// request_source NULL stays visible (legacy/real traffic).
		{ID: 1, Time: 1, RequestModelName: "m", RequestEndpoint: "chat"},
		// mcp stays visible.
		{ID: 2, Time: 2, RequestModelName: "m", RequestEndpoint: "messages", RequestSource: &mcp},
		// model_test source is excluded even when its endpoint looks like normal traffic.
		{ID: 3, Time: 3, RequestModelName: "m", RequestEndpoint: "chat", RequestSource: &modelTest},
		// legacy endpoint-prefix probe rows are still excluded.
		{ID: 4, Time: 4, RequestModelName: "m", RequestEndpoint: "model_test"},
		{ID: 5, Time: 5, RequestModelName: "m", RequestEndpoint: "model_test_responses", RequestSource: &mcp},
	}
	if err := db.GetDB().WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatal(err)
	}

	scope := &model.RelayLogScope{HideModelTest: true}
	var sqlIDs []int64
	q := relayLogApplyScope(db.GetDB().WithContext(ctx).Model(&model.RelayLog{}), scope)
	if err := q.Order("id ASC").Pluck("id", &sqlIDs).Error; err != nil {
		t.Fatal(err)
	}
	var memoryIDs []int64
	for _, row := range rows {
		if RelayLogMatchesScope(row, scope) {
			memoryIDs = append(memoryIDs, row.ID)
		}
	}
	want := []int64{1, 2}
	if !slices.Equal(sqlIDs, want) || !slices.Equal(memoryIDs, want) {
		t.Fatalf("hide_model_test SQL=%v memory=%v want=%v", sqlIDs, memoryIDs, want)
	}
}
