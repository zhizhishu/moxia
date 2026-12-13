package op

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestMCPStatsWindowAttributionAndPrivacy(t *testing.T) {
	ctx := setupRelayLogTest(t)
	const until int64 = 1800000000
	const since = until - 86400
	source := "mcp"
	rows := []model.RelayLog{
		{ID: 1, UserID: 7, Time: since - 86401, RequestSource: &source},
		{ID: 2, UserID: 7, Time: since - 86400, RequestSource: &source, Cost: 1, ImageCount: 1},
		{ID: 3, UserID: 7, Time: since - 1, RequestSource: &source, Error: "old"},
		{ID: 4, UserID: 8, Time: since - 1, RequestSource: &source, Cost: 2},
		{ID: 5, UserID: 7, Time: until, RequestSource: &source},
		{ID: 6, UserID: 7, Time: until - 1, RequestEndpoint: "images_generations", Cost: 99}, // REST
		{ID: 99, UserID: 7, Time: since, RequestSource: &source, RequestEndpoint: "images_generations",
			APIKeyID: 1, RequestAPIKeyName: "z-old", UserName: "z-old", ChannelId: 4, FinalOutputCost: .5, ImageCount: 2},
		{ID: 7, UserID: 7, Time: since + 3600, RequestSource: &source, RequestEndpoint: "mcp_list_image_models", APIKeyID: 2},
		{ID: 8, UserID: 7, Time: until - 1, RequestSource: &source, RequestEndpoint: "images_edits",
			APIKeyID: 2, RequestAPIKeyName: "z-same-second", RequestUserAgent: "z-client", Error: "  hidden-channel\n  failed  "},
		{ID: 9, UserID: 7, Time: until - 1, RequestSource: &source, RequestEndpoint: "images_edits",
			APIKeyID: 1, RequestAPIKeyName: "a-new", UserName: "a-new", RequestUserAgent: "a-client",
			ChannelId: 4, ChannelName: "hidden-channel", ChannelKeyRemark: "hidden-note", RequestIP: "hidden-ip",
			RequestModelName: "public", ActualModelName: "hidden-model", UpstreamResponseModel: "hidden-upstream", BillingModel: "hidden-model",
			Error: "hidden-channel failed", ImageCount: 1, Cost: .25, FinalOutputCost: .25,
			RequestContent: "hidden-body", ResponseContent: "hidden-body", UpstreamRequestBody: "hidden-body",
			Attempts: []model.ChannelAttempt{{ChannelName: "hidden-channel"}}, DebugInfo: &model.RelayLogDebugInfo{}},
		{ID: 10, UserID: 8, Time: until - 1, RequestSource: &source, RequestEndpoint: "images_generations",
			APIKeyID: 3, RequestAPIKeyName: "hidden-key", ChannelId: -1, Error: "hidden-channel failed"},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	all, err := mcpStatsUntil(ctx, model.User{ID: 1, Role: model.UserRoleAdmin}, 1, until)
	if err != nil {
		t.Fatal(err)
	}
	if all.Totals != (MCPUsage{Calls: 5, Failed: 3, Images: 3, Cost: .75}) || all.PrevTotals != (MCPUsage{Calls: 3, Failed: 1, Images: 1, Cost: 3}) {
		t.Fatalf("current=%+v previous=%+v", all.Totals, all.PrevTotals)
	}
	if all.Bucket != "hour" || len(all.Starts) != 24 || len(all.Series) != 24 || len(all.FailedSeries) != 24 ||
		all.Starts[0] != since || all.Starts[23] != until-3600 || all.Series[0] != 1 || all.Series[1] != 1 || all.FailedSeries[23] != 3 {
		t.Fatalf("hours=%v calls=%v failures=%v", all.Starts, all.Series, all.FailedSeries)
	}
	if len(all.TopChannels) != 1 || all.TopChannels[0].ChannelID != 4 || all.TopChannels[0].Calls != 2 || all.TopChannels[0].Cost != .75 {
		t.Fatalf("channels=%+v", all.TopChannels)
	}
	if len(all.TopUsers) != 2 || len(all.TopKeys) != 3 || len(all.Failures) != 2 || len(all.Recent) != 5 {
		t.Fatalf("breakdown=%+v", all)
	}
	u, k := all.TopUsers[0], all.TopKeys[0]
	if u.UserID != 7 || u.Name != "a-new" || u.LastUsedAt != until-1 || u.LastAPIKeyID != 1 || u.LastAPIKeyName != "a-new" || u.LastClient != "a-client" ||
		k.APIKeyID != 1 || k.Name != u.LastAPIKeyName || k.LastUsedAt != u.LastUsedAt || k.LastClient != u.LastClient {
		t.Fatalf("latest user=%+v key=%+v", u, k)
	}
	if len(u.Tools) != 3 || u.Tools[0].Tool != "edit_image" || u.Tools[0].Failed != 2 || u.Tools[0].Cost != .25 ||
		u.Tools[1].Tool != "generate_image" || u.Tools[2].Tool != "list_image_models" {
		t.Fatalf("tool split=%+v", u.Tools)
	}
	if all.Failures[0] != (MCPFailureGroup{Tool: "edit_image", Error: "hidden-channel failed", Count: 2, LastAt: until - 1, SampleLogID: 9}) {
		t.Fatalf("grouping=%+v", all.Failures)
	}
	if row := all.Recent[1]; row.ID != 9 || row.RequestContent != "" || row.ResponseContent != "" || row.UpstreamRequestBody != "" || row.DebugInfo != nil || row.ChannelId != 4 {
		t.Fatalf("admin recent=%+v", row)
	}

	own, err := mcpStatsUntil(ctx, model.User{ID: 7, Role: model.UserRoleUser}, 1, until)
	if err != nil {
		t.Fatal(err)
	}
	if own.Totals.Calls != 4 || own.Totals.Failed != 2 || own.PrevTotals.Calls != 2 || own.PrevTotals.Cost != 1 ||
		own.Series[23] != 2 || own.FailedSeries[23] != 2 || len(own.TopKeys) != 2 || len(own.Failures) != 1 ||
		len(own.TopUsers) != 0 || len(own.TopChannels) != 0 || len(own.Recent) != 4 {
		t.Fatalf("not confined to user 7: %+v", own)
	}
	if row := own.Recent[0]; row.ID != 9 || row.ChannelId != 0 || row.ActualModelName != "public" || row.BillingModel != "public" || row.Error != "[redacted]" || row.Attempts != nil {
		t.Fatalf("user projection=%+v", row)
	}
	encoded, err := json.Marshal(own)
	if err != nil || strings.Contains(string(encoded), "hidden-") || !strings.Contains(string(encoded), `"top_users":[]`) || !strings.Contains(string(encoded), `"top_channels":[]`) {
		t.Fatalf("unsafe or incomplete user payload: %s (%v)", encoded, err)
	}
}

func TestMCPStatsDayBucketsAndCaps(t *testing.T) {
	ctx := setupRelayLogTest(t)
	const until int64 = 1800000000
	source := "mcp"
	var rows []model.RelayLog
	for i := 1; i <= 23; i++ {
		rows = append(rows, model.RelayLog{
			ID: int64(i), UserID: 1, Time: until - int64(i), RequestSource: &source,
			RequestEndpoint: "images_edits", Error: strconv.Itoa(i) + strings.Repeat("错", 250),
		})
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, days := range []int{7, 30} {
		s, err := mcpStatsUntil(ctx, model.User{ID: 1, Role: model.UserRoleAdmin}, days, until)
		if err != nil {
			t.Fatal(err)
		}
		if s.Bucket != "day" || len(s.Starts) != days || len(s.Series) != days || len(s.FailedSeries) != days ||
			s.Starts[0] != until-int64(days)*86400 || s.Series[days-1] != 23 || s.FailedSeries[days-1] != 23 {
			t.Fatalf("%d days: starts=%v series=%v failed=%v", days, s.Starts, s.Series, s.FailedSeries)
		}
		if len(s.Recent) != 20 || s.Recent[19].ID != 20 || len(s.Failures) != 20 || s.Failures[0].SampleLogID != 1 || len([]rune(s.Failures[0].Error)) != 240 {
			t.Fatalf("recent=%v failures=%+v", relayLogIDs(s.Recent), s.Failures)
		}
	}
}
