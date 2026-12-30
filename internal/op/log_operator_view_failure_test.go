package op

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func TestOperatorFailureDocumentsDetailAndExport(t *testing.T) {
	ctx := setupRelayLogTest(t)
	admin := model.User{Username: "failure-view-admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	owner := model.User{Username: "failure-view-owner", Role: model.UserRoleUser, Status: model.UserStatusActive}
	for _, user := range []*model.User{&admin, &owner} {
		if err := db.GetDB().Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	const doc = " \r\n{\"n\":1e+3,\"n\":2,\"detail\":\"token=fixture-document <a> 中文\"}\n"
	const url = "https://provider.invalid/compat%2Fv1/chat?alt=sse"
	calls := []model.RelayLogDebugCall{
		{ChannelID: 1, Status: 503, URL: url, ErrorBodyState: "complete", ErrorBody: doc},
		{ChannelID: 2, Status: 500, ErrorBodyState: "complete"},
		{ChannelID: 3, Status: 504, ErrorBodyState: "not_read"},
		{ChannelID: 4, Status: 502, ErrorBodyState: "incomplete", ErrorBody: "part \n"},
		{ChannelID: 5, Status: 401, ErrorBodyState: "read_error"},
		{ChannelID: 6, Status: 429, ErrorBodyState: "size_limit", ErrorBody: "{"},
		{ChannelID: 7, Status: 502, ErrorBodyState: "row_limit"},
		{ChannelID: 8, Status: 503, ErrorBody: "legacy, unknown completeness"},
		{ChannelID: 9, Error: "  transport summary " + url + "  "},
	}
	row := model.RelayLog{
		ID: 98127, Time: 98127, UserID: owner.ID, Error: "fixture-failure " + url,
		RequestContent: doc, UpstreamRequestBody: doc, ResponseContent: doc,
		DebugInfo: &model.RelayLogDebugInfo{Truncated: true, Calls: calls},
	}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	check := func(got *model.RelayLog) {
		t.Helper()
		if got == nil || got.ID != row.ID || got.UserID != owner.ID || got.DebugInfo == nil || !got.DebugInfo.Truncated ||
			!reflect.DeepEqual(got.DebugInfo.Calls, calls) || got.Error != row.Error || got.RequestContent != doc ||
			got.UpstreamRequestBody != doc || got.ResponseContent != doc {
			t.Fatal("authorized view changed stored text, state, path or ownership")
		}
	}
	detail, err := RelayLogGetByID(ctx, row.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	ProjectOperatorLogContent(detail)
	check(detail)
	var full bytes.Buffer
	viewer := RelayLogExportViewer{ActorUserID: admin.ID, IsAdmin: true}
	if err := RelayLogStreamExportNDJSON(ctx, &full, nil, nil, 10, nil, false, viewer); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(&full)
	var header RelayLogExportHeader
	var exported model.RelayLog
	if err := dec.Decode(&header); err != nil || header.Redacted {
		t.Fatalf("bad full export header: %v", err)
	}
	if err := dec.Decode(&exported); err != nil {
		t.Fatal(err)
	}
	check(&exported)

	scope := &model.RelayLogScope{UserID: owner.ID, Redact: true, UserProjection: true}
	own, err := RelayLogGetByID(ctx, row.ID, scope)
	if err != nil || own == nil || own.DebugInfo != nil || own.Error == row.Error || own.RequestContent != "" || own.ResponseContent != "" || own.UpstreamRequestBody != "" {
		t.Fatalf("ordinary detail leaked administrator evidence: %v", err)
	}
	other := &model.RelayLogScope{UserID: owner.ID + 1000, Redact: true, UserProjection: true}
	if got, err := RelayLogGetByID(ctx, row.ID, other); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
		t.Fatal("cross-user detail must not reveal the row")
	}
	var out bytes.Buffer
	ordinary := RelayLogExportViewer{ActorUserID: owner.ID}
	if err := RelayLogStreamExportNDJSON(ctx, &out, nil, nil, 10, scope, false, ordinary); err == nil || out.Len() != 0 {
		t.Fatal("ordinary full export was not rejected before writing")
	}
	if err := RelayLogStreamExportNDJSON(ctx, &out, nil, nil, 10, scope, true, ordinary); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte("debug_info")) || bytes.Contains(out.Bytes(), []byte("fixture-document")) || bytes.Contains(out.Bytes(), []byte("provider.invalid")) {
		t.Fatal("private failure evidence leaked into the user summary")
	}
}
