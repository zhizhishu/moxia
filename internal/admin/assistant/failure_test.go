package assistant

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestAssistantFailureArguments(t *testing.T) {
	for _, raw := range []string{
		`null`, `[]`, `{}`, `{"user_id":2}`, `{"period":"yesterday"} {}`, `{"Period":"yesterday"}`,
		`{"period":"today","period":"yesterday"}`, `{"period":"today","\u0070eriod":"yesterday"}`,
		`{"period":"today","user_id":1,"user_id":2}`, `{"period":""}`, `{"period":null}`, `{"period":"forever"}`,
		`{"period":"today","user_id":0}`, `{"period":"today","user_id":-1}`, `{"period":"today","user_id":null}`,
		`{"period":"today","user_id":"2"}`, `{"period":"today","user_id":1.0}`, `{"period":"today","user_id":1e2}`,
		`{"period":"today","user_id":9999999999999999999999}`, `{"period":"today","USER_ID":5}`,
		`{"period":"yesterday","log_id":"12"}`, `{"period":"today","sql":"select"}`, `{"period":"today","limit":5000}`,
		`{"period":"today","from":"2022-01-01","to":"2022-01-02"}`, `{"from":"2022-01-01"}`,
		`{"from":"2022-02-30","to":"2022-03-01"}`, `{"from":"2022-03-01","to":"2022-01-01"}`,
		`{"from":"20220301","to":"20220302"}`, `{"period":"today","include_sample":true}`, strings.Repeat(" ", 513) + `{"period":"today"}`,
	} {
		if _, err := failureArgs(json.RawMessage(raw)); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("accepted invalid tool arguments: %s", raw)
		}
	}
	for raw, want := range map[string]op.AssistantFailureQuery{
		`{"period":"yesterday"}`: {Period: "yesterday"}, `{"period":"today","user_id":2}`: {Period: "today", UserID: 2},
		`{"user_id":7,"period":"last_24h"}`:                   {Period: "last_24h", UserID: 7},
		`{"to":"2022-01-02","user_id":5,"from":"2022-01-01"}`: {From: "2022-01-01", To: "2022-01-02", UserID: 5},
	} {
		if got, err := failureArgs(json.RawMessage(raw)); err != nil || got != want {
			t.Errorf("query %s: %+v, %v", raw, got, err)
		}
	}
}

func TestAssistantFailureSamplesAreRunBound(t *testing.T) {
	ctx := setupEvidenceTest(t)
	if err := op.SettingSetString(model.SettingKeyStatsTimezone, "UTC"); err != nil {
		t.Fatal(err)
	}
	const sampleID = "9007199254741123"
	const sampleNumber int64 = 9007199254741123
	at := time.Date(2023, 4, 3, 1, 0, 0, 0, time.UTC).Unix()
	rows := []model.RelayLog{
		{ID: sampleNumber, UserID: 73, Time: at, ErrorCode: model.RelayLogErrorCodeRouteUnresolvedLegacy, ErrorStatus: 503,
			Attempts: []model.ChannelAttempt{{ChannelID: 42, ChannelName: "private-fixture", ModelName: "private-fixture", Status: model.AttemptFailed, HTTPStatus: 503, Duration: 832, DispatchMode: "serial", Msg: "private-fixture"}, {ChannelID: 43, Status: model.AttemptFailed, DispatchMode: "race", Msg: model.AttemptMsgRacedOut}},
			UserName: "private-fixture", RequestAPIKeyName: "private-fixture", RequestPath: "https://private-fixture.invalid", RequestContent: "private-fixture", ResponseContent: "private-fixture", Error: "private-fixture"},
		{ID: 42, UserID: 73, Time: at + 1, ErrorCode: model.RelayLogErrorCodeRouteUnresolved},
		{ID: 43, UserID: 41, Time: at + 1, ErrorCode: "private-fixture"},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	stage := model.RequestAuditRecord{ID: 756, RelayLogID: sampleNumber, Method: "local", Verdict: "block", SampleText: "private-fixture"}
	if err := db.GetDB().Create(&stage).Error; err != nil {
		t.Fatal(err)
	}
	var run, other FailureReads
	if _, err := run.Sample(ctx, sampleID); !errors.Is(err, ErrInvalidScope) {
		t.Fatal("allowed lookup before inspection")
	}
	for _, raw := range []string{`{"from":"2020-01-01","to":"2020-12-31"}`, `{"from":"2999-01-01","to":"2999-01-02"}`} {
		if _, err := run.Inspect(ctx, json.RawMessage(raw)); !errors.Is(err, ErrInvalidScope) {
			t.Fatal("date range bypassed validation")
		}
	}
	report, err := run.Inspect(ctx, json.RawMessage(`{"from":"2023-04-03","to":"2023-04-03","user_id":73}`))
	if err != nil || len(report.Users) != 1 || report.Failed != 2 || report.Users[0].Sample == nil || report.Users[0].Sample.LogID != sampleID {
		t.Fatalf("report %+v, %v", report, err)
	}
	body, err := json.Marshal(report)
	if err != nil || strings.Contains(string(body), "private-fixture") || !strings.Contains(string(body), "未选中可用路由") {
		t.Fatal("log fields or unknown code exposed")
	}
	for _, id := range []string{"", "42", "43", "0" + sampleID, "+" + sampleID, sampleID + " ", "9007199254741124"} {
		if _, err := run.Sample(ctx, id); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("accepted non-representative ID %q", id)
		}
	}
	if _, err := other.Sample(ctx, sampleID); !errors.Is(err, ErrInvalidScope) {
		t.Fatal("a new run inherited an old sample")
	}
	ev, err := run.Sample(ctx, sampleID)
	if err != nil || !strings.Contains(evidenceAllText(ev), "#756") || !strings.Contains(evidenceAllText(ev), "渠道 #42 · 顺序 · 失败 · HTTP 503 · 832 ms") || !strings.Contains(evidenceAllText(ev), "竞速取消") || strings.Contains(evidenceAllText(ev), "private-fixture") {
		t.Fatalf("unexpected audit evidence %+v, %v", ev, err)
	}
	if err := db.GetDB().Where("id = ?", sampleNumber).Delete(&model.RelayLog{}).Error; err != nil {
		t.Fatal(err)
	}
	ev, err = run.Sample(ctx, sampleID)
	if err != nil || !strings.Contains(evidenceAllText(ev), "无落库明细") || strings.Contains(evidenceAllText(ev), "#756") {
		t.Fatalf("missing row was guessed or substituted: %+v, %v", ev, err)
	}
}
