package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/router"
)

func TestChannelAttemptsAdminOnlyAndValidation(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: "attempts-user",
		Password: "temporary-password",
		Role:     model.UserRoleUser,
		Status:   model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create non-admin user: %v", err)
	}

	channelA := model.Channel{
		Name:     "attempts-a",
		Type:     0,
		Enabled:  true,
		BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-a"}},
		Model:    "wire-a",
	}
	channelB := model.Channel{
		Name:     "attempts-b",
		Type:     0,
		Enabled:  true,
		BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-b"}},
		Model:    "wire-b",
	}
	if err := op.ChannelCreate(&channelA, ctx); err != nil {
		t.Fatalf("create channel A: %v", err)
	}
	if err := op.ChannelCreate(&channelB, ctx); err != nil {
		t.Fatalf("create channel B: %v", err)
	}
	storedA, err := op.ChannelGet(channelA.ID, ctx)
	if err != nil || len(storedA.Keys) != 1 {
		t.Fatalf("read channel A keys: %+v, err=%v", storedA, err)
	}
	storedB, err := op.ChannelGet(channelB.ID, ctx)
	if err != nil || len(storedB.Keys) != 1 {
		t.Fatalf("read channel B keys: %+v, err=%v", storedB, err)
	}
	keyA, keyB := storedA.Keys[0].ID, storedB.Keys[0].ID
	if keyA <= 0 || keyB <= 0 {
		t.Fatalf("real channel key ids were not persisted: A=%d B=%d", keyA, keyB)
	}

	now := time.Now().Unix()
	rows := []model.RelayLog{
		{ID: 9001, Time: now - 30, ChannelId: channelA.ID, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, RequestContent: "PRIVATE_REQUEST_BODY", ResponseContent: "PRIVATE_RESPONSE_BODY", Attempts: []model.ChannelAttempt{{ChannelID: channelA.ID, ChannelKeyID: keyA, ChannelName: channelA.Name, ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200, Duration: 11}}},
		{ID: 9002, Time: now - 10, ChannelId: channelB.ID, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-b", TotalAttempts: 2, Attempts: []model.ChannelAttempt{{ChannelID: channelA.ID, ChannelKeyID: keyA, ChannelName: channelA.Name, ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptFailed, HTTPStatus: 429, Duration: 20, Msg: "upstream rate limited"}, {ChannelID: channelB.ID, ChannelKeyID: keyB, ChannelName: channelB.Name, ModelName: "wire-b", AttemptNum: 2, Status: model.AttemptSuccess, HTTPStatus: 200, Duration: 30}}},
		{ID: 9003, Time: now - 5, ChannelId: channelA.ID, RequestEndpoint: "model_test_chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA.ID, ChannelKeyID: keyA, ChannelName: channelA.Name, ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200}}},
		{ID: 9004, Time: now - 4, ChannelId: channelA.ID, RequestEndpoint: "circuit_probe", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA.ID, ChannelKeyID: keyA, ChannelName: channelA.Name, ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200}}},
		{ID: 9005, Time: now - 90000, ChannelId: channelA.ID, RequestEndpoint: "chat", RequestModelName: "alias-a", ActualModelName: "wire-a", TotalAttempts: 1, Attempts: []model.ChannelAttempt{{ChannelID: channelA.ID, ChannelKeyID: keyA, ChannelName: channelA.Name, ModelName: "wire-a", AttemptNum: 1, Status: model.AttemptSuccess, HTTPStatus: 200}}},
	}
	if err := db.GetDB().WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatalf("seed relay logs: %v", err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatalf("register routes: %v", err)
	}
	const path = "/api/v1/channel/attempts"
	call := func(query, token string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path+query, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: status=%d want=%d body=%s", query, rec.Code, want, rec.Body.String())
		}
		return rec
	}
	decodeAttempts := func(rec *httptest.ResponseRecorder) (map[string]json.RawMessage, []map[string]any) {
		t.Helper()
		var envelope struct {
			Code int
			Data json.RawMessage
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode envelope: %v body=%s", err, rec.Body.String())
		}
		if envelope.Code != http.StatusOK {
			t.Fatalf("envelope code = %d, body=%s", envelope.Code, rec.Body.String())
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal(envelope.Data, &data); err != nil {
			t.Fatalf("decode data: %v", err)
		}
		var attempts []map[string]any
		if err := json.Unmarshal(data["attempts"], &attempts); err != nil {
			t.Fatalf("decode attempts: %v", err)
		}
		return data, attempts
	}

	base := "?channel_id=" + strconv.Itoa(channelA.ID)
	rec := call(base+"&channel_key_id="+strconv.Itoa(keyA)+"&model=wire-a", settingAuthAdminToken, 200)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("channel attempts must not be cached")
	}
	for _, forbidden := range []string{"PRIVATE_REQUEST_BODY", "PRIVATE_RESPONSE_BODY", "request_content", "response_content"} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Fatalf("narrow-column response leaked %q", forbidden)
		}
	}
	data, attempts := decodeAttempts(rec)
	if string(data["attempts"]) == "null" {
		t.Fatal("attempts must be an array, not null")
	}
	if len(attempts) != 2 {
		t.Fatalf("channel A attempts = %d, want 2: %s", len(attempts), rec.Body.String())
	}
	if attempts[0]["log_id"] != float64(9002) || attempts[0]["channel_id"] != float64(channelA.ID) || attempts[0]["channel_key_id"] != float64(keyA) || attempts[0]["status"] != "failed" || attempts[0]["success"] != false || attempts[0]["request_total_attempts"] != float64(2) {
		t.Fatalf("fallback row misattributed: %+v", attempts[0])
	}
	if attempts[1]["log_id"] != float64(9001) || attempts[1]["status"] != "success" || attempts[1]["success"] != true {
		t.Fatalf("real success attempt = %+v", attempts[1])
	}

	windowQuery := base + "&channel_key_id=" + strconv.Itoa(keyA) + "&model=wire-a&start_time=" + strconv.FormatInt(now-60, 10) + "&end_time=" + strconv.FormatInt(now, 10)
	_, attemptsWindow := decodeAttempts(call(windowQuery, settingAuthAdminToken, 200))
	if len(attemptsWindow) != 2 {
		t.Fatalf("explicit window attempts = %d, want 2", len(attemptsWindow))
	}

	recB := call("?channel_id="+strconv.Itoa(channelB.ID)+"&channel_key_id="+strconv.Itoa(keyB), settingAuthAdminToken, 200)
	_, attemptsB := decodeAttempts(recB)
	if len(attemptsB) != 1 || attemptsB[0]["log_id"] != float64(9002) || attemptsB[0]["channel_id"] != float64(channelB.ID) || attemptsB[0]["success"] != true || attemptsB[0]["status"] != "success" {
		t.Fatalf("fallback channel own attempt = %+v", attemptsB)
	}

	recEmpty := call(base+"&channel_key_id=999999", settingAuthAdminToken, 200)
	dataEmpty, attemptsEmpty := decodeAttempts(recEmpty)
	if len(attemptsEmpty) != 0 || string(dataEmpty["attempts"]) != "[]" {
		t.Fatalf("unknown key attempts = %s, want []", recEmpty.Body.String())
	}

	call(base, jwtBearer(t, admin), 200)
	call(base, jwtBearer(t, user), 403)
	call(base, "", 401)
	call(base, "invalid", 401)

	for _, query := range []string{
		"",
		"?channel_id=0",
		"?channel_id=abc",
		"?channel_id=attempts-a",
		base + "&channel_key_id=0",
		base + "&channel_key_id=abc",
		base + "&start_time=1",
		base + "&start_time=200&end_time=100",
		base + "&start_time=1&end_time=2678401",
		base + "&hours=0",
		base + "&hours=721",
		base + "&hours=abc",
		base + "&hours=1&start_time=1&end_time=2",
		base + "&limit=0",
		base + "&limit=abc",
	} {
		call(query, settingAuthAdminToken, 400)
	}
	call(base+"&limit=500", settingAuthAdminToken, 200)
}
