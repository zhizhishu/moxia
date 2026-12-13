package op

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestRelayLogRequestSourceAcrossSQLCacheAndStream(t *testing.T) {
	ctx := setupRelayLogTest(t)
	mcp, other := "mcp", "unknown"
	rows := []model.RelayLog{
		{ID: 1, UserID: 7, RequestEndpoint: "images_generations"},
		{ID: 2, UserID: 7, RequestSource: &mcp, RequestEndpoint: "images_generations"},
		{ID: 3, UserID: 8, RequestSource: &mcp},
		{ID: 4, UserID: 7, RequestSource: &other},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	keys := make(map[string]bool)
	for source, want := range map[string][]int64{"": {1, 2, 4}, mcp: {2}, other: nil} {
		scope := model.RelayLogScope{UserID: 7, RequestSource: source, UserProjection: true}
		encoded, err := json.Marshal(scope)
		if err != nil || keys[string(encoded)] {
			t.Fatalf("cache scope collided: %s (%v)", encoded, err)
		}
		keys[string(encoded)] = true
		var ids, live []int64
		q := relayLogApplyScope(db.GetDB().WithContext(ctx).Model(&model.RelayLog{}), &scope)
		if err := q.Order("id").Pluck("id", &ids).Error; err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if RelayLogMatchesScope(row, &scope) {
				live = append(live, row.ID)
			}
		}
		if !slices.Equal(ids, want) || !slices.Equal(live, want) {
			t.Fatalf("source=%q SQL=%v memory/SSE=%v want=%v", source, ids, live, want)
		}
	}
}
