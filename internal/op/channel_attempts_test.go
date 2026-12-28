package op

import (
	"context"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func seedChannelAttemptLog(t *testing.T, ctx context.Context, row model.RelayLog) {
	t.Helper()
	if row.ID == 0 || row.Time == 0 {
		t.Fatalf("fixture row needs id and time: %+v", row)
	}
	if err := db.GetDB().WithContext(ctx).Create(&row).Error; err != nil {
		t.Fatalf("seed relay log %d: %v", row.ID, err)
	}
}

func TestChannelRecentAttemptsAttributesRealAttemptsWithoutFallbackSuccess(t *testing.T) {
	ctx := setupRelayLogTest(t)
	const (
		channelA = 10
		channelB = 20
		keyA     = 101
		keyA2    = 102
		keyB     = 202
	)
	modelTestSource := "model_test"
	seed := func(row model.RelayLog) { seedChannelAttemptLog(t, ctx, row) }
	seed(model.RelayLog{ID: 101, Time: 1000, ChannelId: channelA, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200, Duration: 12}}})
	seed(model.RelayLog{ID: 102, Time: 1010, ChannelId: channelB, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-b", TotalAttempts: 2, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptFailed, HTTPStatus: 429, Duration: 30, Msg: "upstream rate limited"}, {ChannelID: channelB, ChannelKeyID: keyB, ChannelName: "channel-b", ModelName: "wire-b", AttemptNum: 2, Status: model.AttemptSuccess, HTTPStatus: 200, Duration: 40}}})
	seed(model.RelayLog{ID: 103, Time: 1020, ChannelId: channelA, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA2, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptFailed, HTTPStatus: 401, Duration: 9, Msg: "invalid credential"}}})
	seed(model.RelayLog{ID: 104, Time: 1030, ChannelId: channelA, RequestEndpoint: "model_test_chat", RequestSource: &modelTestSource, RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200}}})
	seed(model.RelayLog{ID: 105, Time: 1040, ChannelId: channelA, RequestEndpoint: "chat", RequestSource: &modelTestSource, RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200}}})
	seed(model.RelayLog{ID: 106, Time: 1050, ChannelId: channelA, RequestEndpoint: "circuit_probe", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200}}})
	seed(model.RelayLog{ID: 107, Time: 1060, ChannelId: channelA, RequestEndpoint: "hlwy_sampling", RequestSource: &modelTestSource, RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200}}})
	seed(model.RelayLog{ID: 108, Time: 1070, ChannelId: channelA, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSkipped, Msg: "no available key"}}})
	seed(model.RelayLog{ID: 109, Time: 1080, ChannelId: channelA, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 0, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptFailed, Msg: model.AttemptMsgRacedOut}}})
	seed(model.RelayLog{ID: 110, Time: 1090, ChannelId: channelA, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200, OutputIncompleteReason: model.RelayLogOutputIncompleteUpstreamMissingTerminal}}})
	seed(model.RelayLog{ID: 112, Time: 1095, ChannelId: channelA, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 2, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptFailed, HTTPStatus: 500, Duration: 15, Msg: "upstream error"}, {ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 2, Status: model.AttemptSuccess, HTTPStatus: 200, Duration: 18}}})
	seed(model.RelayLog{ID: 111, Time: 2000, ChannelId: channelA, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA, ChannelKeyID: keyA, ChannelName: "channel-a", ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200}}})

	window := ChannelAttemptsOptions{ChannelID: channelA, ChannelKeyID: keyA, Model: "wire-a", StartTime: 900, EndTime: 1500, Limit: 10}
	got, err := ChannelRecentAttempts(ctx, window)
	if err != nil {
		t.Fatalf("query recent attempts: %v", err)
	}
	if got.ChannelID != channelA || got.ChannelKeyID != keyA || got.Model != "wire-a" {
		t.Fatalf("echoed filters = %+v", got)
	}
	if got.Window != (ChannelAttemptsWindow{StartTime: 900, EndTime: 1500, Seconds: 600}) {
		t.Fatalf("window = %+v", got.Window)
	}
	wantLogIDs := []int64{112, 112, 110, 108, 102, 101}
	wantAttempts := []int{2, 1, 1, 1, 1, 1}
	wantStatuses := []model.AttemptStatus{model.AttemptSuccess, model.AttemptFailed, model.AttemptSuccess, model.AttemptSkipped, model.AttemptFailed, model.AttemptSuccess}
	wantSuccess := []bool{true, false, false, false, false, true}
	if len(got.Attempts) != len(wantLogIDs) {
		t.Fatalf("attempts = %d, want %d: %+v", len(got.Attempts), len(wantLogIDs), got.Attempts)
	}
	for i, rec := range got.Attempts {
		if rec.LogID != wantLogIDs[i] || rec.AttemptNum != wantAttempts[i] || rec.Status != wantStatuses[i] || rec.Success != wantSuccess[i] {
			t.Fatalf("attempt %d = %+v, want log=%d num=%d status=%s success=%t", i, rec, wantLogIDs[i], wantAttempts[i], wantStatuses[i], wantSuccess[i])
		}
		if rec.ChannelID != channelA || rec.ChannelKeyID != keyA {
			t.Fatalf("attempt %d attributed to %d/%d, want %d/%d", i, rec.ChannelID, rec.ChannelKeyID, channelA, keyA)
		}
	}
	if got.Attempts[2].OutputIncompleteReason != model.RelayLogOutputIncompleteUpstreamMissingTerminal {
		t.Fatalf("incomplete attempt lost its reason: %+v", got.Attempts[2])
	}
	if got.Attempts[4].RequestTotalAttempts != 2 || got.Attempts[4].Msg != "upstream rate limited" {
		t.Fatalf("fallback row attribution = %+v", got.Attempts[4])
	}
	if got.HasMore || got.Truncated || got.ScannedRows == 0 {
		t.Fatalf("pagination metadata = has_more:%t truncated:%t scanned:%d", got.HasMore, got.Truncated, got.ScannedRows)
	}

	// Without the key filter the same channel returns the sibling key attempt too.
	allKeys, err := ChannelRecentAttempts(ctx, ChannelAttemptsOptions{ChannelID: channelA, Model: "wire-a", StartTime: 900, EndTime: 1500, Limit: 20})
	if err != nil {
		t.Fatalf("query channel attempts without key: %v", err)
	}
	wantKeyOrder := []int{keyA, keyA, keyA, keyA, keyA2, keyA, keyA}
	if len(allKeys.Attempts) != len(wantKeyOrder) {
		t.Fatalf("all-key attempts = %d, want %d: %+v", len(allKeys.Attempts), len(wantKeyOrder), allKeys.Attempts)
	}
	for i, rec := range allKeys.Attempts {
		if rec.ChannelKeyID != wantKeyOrder[i] {
			t.Fatalf("all-key attempt %d key = %d, want %d", i, rec.ChannelKeyID, wantKeyOrder[i])
		}
	}

	// Querying the fallback channel returns only its own successful attempt.
	fallback, err := ChannelRecentAttempts(ctx, ChannelAttemptsOptions{ChannelID: channelB, StartTime: 900, EndTime: 1500})
	if err != nil {
		t.Fatalf("query fallback channel: %v", err)
	}
	if len(fallback.Attempts) != 1 || fallback.Attempts[0].ChannelID != channelB || fallback.Attempts[0].ChannelKeyID != keyB || !fallback.Attempts[0].Success || fallback.Attempts[0].Status != model.AttemptSuccess {
		t.Fatalf("fallback channel attempts = %+v", fallback.Attempts)
	}

	// The client-visible alias matches the request model column; an unknown model returns none.
	byAlias, err := ChannelRecentAttempts(ctx, ChannelAttemptsOptions{ChannelID: channelA, ChannelKeyID: keyA, Model: " alias-a ", StartTime: 900, EndTime: 1500, Limit: 20})
	if err != nil || len(byAlias.Attempts) != len(wantLogIDs) {
		t.Fatalf("alias model query = %d attempts, err=%v", len(byAlias.Attempts), err)
	}
	none, err := ChannelRecentAttempts(ctx, ChannelAttemptsOptions{ChannelID: channelA, ChannelKeyID: keyA, Model: "other-model", StartTime: 900, EndTime: 1500})
	if err != nil || none.Attempts == nil || len(none.Attempts) != 0 {
		t.Fatalf("unknown model query = %#v, err=%v", none.Attempts, err)
	}
	// The fallback channel's actual model must not make channel A's failed attempt match.
	fallbackModel, err := ChannelRecentAttempts(ctx, ChannelAttemptsOptions{ChannelID: channelA, ChannelKeyID: keyA, Model: "wire-b", StartTime: 900, EndTime: 1500})
	if err != nil || len(fallbackModel.Attempts) != 0 {
		t.Fatalf("fallback actual model leaked into channel A attempts: %#v, err=%v", fallbackModel.Attempts, err)
	}

	// Limit is a strict page cap; has_more reports that another matching attempt exists.
	page, err := ChannelRecentAttempts(ctx, ChannelAttemptsOptions{ChannelID: channelA, ChannelKeyID: keyA, Model: "wire-a", StartTime: 900, EndTime: 1500, Limit: 2})
	if err != nil || len(page.Attempts) != 2 || !page.HasMore {
		t.Fatalf("limited page = %d has_more=%t err=%v", len(page.Attempts), page.HasMore, err)
	}
	if page.Attempts[0].LogID != 112 || page.Attempts[0].AttemptNum != 2 || page.Attempts[1].LogID != 112 || page.Attempts[1].AttemptNum != 1 {
		t.Fatalf("limited page order = %+v", page.Attempts)
	}
}

func TestChannelRecentAttemptsValidatesWindowAndFilters(t *testing.T) {
	ctx := setupRelayLogTest(t)
	for _, tc := range []struct {
		name string
		opts ChannelAttemptsOptions
	}{
		{"missing channel", ChannelAttemptsOptions{StartTime: 1, EndTime: 2}},
		{"negative key", ChannelAttemptsOptions{ChannelID: 1, ChannelKeyID: -1, StartTime: 1, EndTime: 2}},
		{"missing start", ChannelAttemptsOptions{ChannelID: 1, EndTime: 2}},
		{"missing end", ChannelAttemptsOptions{ChannelID: 1, StartTime: 1}},
		{"reversed window", ChannelAttemptsOptions{ChannelID: 1, StartTime: 200, EndTime: 100}},
		{"too wide window", ChannelAttemptsOptions{ChannelID: 1, StartTime: 1, EndTime: 1 + int64(ChannelAttemptsMaxWindow/time.Second) + 1}},
	} {
		if _, err := ChannelRecentAttempts(ctx, tc.opts); err == nil {
			t.Fatalf("%s: expected validation error", tc.name)
		}
	}
}
