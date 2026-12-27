package op

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestUsageReportAuditAliases(t *testing.T) {
	ctx := setupRelayLogTest(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	rng := mustStatsRange(t, "2026-06-15", "2026-06-15", now)
	user := model.User{ID: 31, Role: model.UserRoleUser}
	admin := model.User{ID: 31, Role: model.UserRoleAdmin}
	const internal = "private-target"
	logs := []model.RelayLog{
		{ID: 1, Time: rng.Start, UserID: user.ID, APIKeyID: 41, RequestModelName: internal, ActualModelName: internal, ErrorCode: model.RelayLogErrorCodeRequestAuditBlocked, ErrorStatus: 200, ErrorStrategy: "local_request_audit;reason=decisions:fixture;upstream_forwarded=false"},
		{ID: 2, Time: rng.Start + 1, UserID: user.ID, APIKeyID: 41, RequestModelName: "public-a", ActualModelName: internal, ErrorCode: model.RelayLogErrorCodeRequestAuditBlocked},
		{ID: 3, Time: rng.Start + 2, UserID: user.ID, APIKeyID: 41, RequestModelName: "public-a", ActualModelName: internal, ChannelId: 12, Cost: 1.5},
		{ID: 4, Time: rng.Start + 3, UserID: user.ID, APIKeyID: 41, ActualModelName: internal, ErrorCode: model.RelayLogErrorCodeRequestAuditBlocked},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatal(err)
	}
	// Simulate a zero-channel audit bucket created before the alias fix.
	if err := db.GetDB().Create(&model.StatsUsageRollup{BucketHour: rng.Start, UserID: user.ID, APIKeyID: 41, ModelName: internal, Requests: 1, Failed: 1}).Error; err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"user", "apikey", "model", "day"} {
		report, err := UsageReportGet(ctx, user, rng, UsageReportFilter{Group: group})
		if err != nil || report.Summary.Requests() != 5 || report.Summary.TotalCost != 1.5 || report.Daily[0].Models["public-a"] != 1.5 {
			t.Fatalf("%s totals or alias changed: %+v %v", group, report, err)
		}
		var csv bytes.Buffer
		if err := WriteUsageReportCSV(&csv, report); err != nil {
			t.Fatal(err)
		}
		if _, leaked := report.Daily[0].Models[internal]; leaked || strings.Contains(csv.String(), internal) {
			t.Errorf("%s revealed a mapped name in daily or CSV", group)
		}
	}
	for _, tc := range []struct {
		actor model.User
		name  string
		want  int64
	}{{user, internal, 0}, {admin, internal, 3}, {user, "public-a", 2}, {user, "unknown", 3}} {
		report, err := UsageReportGet(ctx, tc.actor, rng, UsageReportFilter{Group: "model", Model: tc.name})
		if err != nil || report.Summary.Requests() != tc.want || (tc.want == 0 && len(report.Rows) != 0) {
			t.Errorf("admin=%t filter=%s got=%d want=%d err=%v", tc.actor.IsAdmin(), tc.name, report.Summary.Requests(), tc.want, err)
		}
	}
	for column, id := range map[string]int{"user_id": user.ID, "api_key_id": 41} {
		view, err := relayUsageAt(column, id, UserUsageRangeAll, now, ctx)
		if err != nil || view.TotalCost != 1.5 {
			t.Fatalf("%s totals: %+v %v", column, view, err)
		}
		for _, m := range view.TopModels {
			if m.Model == internal {
				t.Errorf("%s history revealed a pre-fix rollup", column)
			}
		}
	}
}
