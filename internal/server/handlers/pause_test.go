package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func setupUserPauseAdminEnv(t *testing.T) userAdminEnv {
	t.Helper()
	env := setupUserAdminEnv(t)
	if err := db.GetDB().AutoMigrate(&model.UserPause{}); err != nil {
		t.Fatalf("auto migrate user pause: %v", err)
	}
	if err := op.UserPauseRefreshCache(env.ctx); err != nil {
		t.Fatalf("refresh user pause cache: %v", err)
	}
	return env
}

func TestUserPauseAdminRoutesRejectNonAdmin(t *testing.T) {
	env := setupUserPauseAdminEnv(t)
	plain := env.newUser(t, "pause-plain", 1)
	userToken := jwtBearer(t, plain)
	cases := []struct {
		method, target string
		body           any
	}{
		{http.MethodGet, "/api/v1/user/pause/list", nil},
		{http.MethodPost, "/api/v1/user/pause", map[string]any{"user_id": plain.ID, "scope": "user"}},
		{http.MethodPost, "/api/v1/user/pause/resume", map[string]any{"id": 1}},
	}
	for _, c := range cases {
		for _, token := range []string{"", userToken} {
			rec, _ := env.do(t, c.method, c.target, token, c.body)
			if rec.Code == http.StatusOK {
				t.Fatalf("%s %s with token=%v must be refused, got 200 %s", c.method, c.target, token != "", rec.Body.String())
			}
		}
	}
	if active, err := op.UserPauseActive(env.ctx, plain.ID, "", time.Now()); err != nil || active {
		t.Fatalf("refused request created a pause: active=%v err=%v", active, err)
	}
	if got, err := op.UserGet(plain.ID); err != nil || got.Status != model.UserStatusActive {
		t.Fatalf("refused request changed user status: %+v err=%v", got, err)
	}
}

func TestUserPauseAdminCreateListAndResume(t *testing.T) {
	env := setupUserPauseAdminEnv(t)
	u := env.newUser(t, "pause-target", 10)
	expires := time.Now().Add(time.Hour).Unix()

	rec, data := env.do(t, http.MethodPost, "/api/v1/user/pause", env.token, map[string]any{
		"user_id": u.ID, "scope": "user", "reason": "manual check", "expires_at": expires,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create pause: %d %s", rec.Code, rec.Body.String())
	}
	var created userPauseCreateResponse
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.ID == 0 || created.State != model.UserPauseStateActive || !created.Active ||
		created.CreatedBy != env.admin.ID || created.CreatedByName != env.admin.Username ||
		created.CreatedAt <= 0 || created.StartAt <= 0 || created.ExpiresAt != expires {
		t.Fatalf("created pause = %+v", created)
	}
	if got, err := op.UserGet(u.ID); err != nil || got.Status != model.UserStatusActive {
		t.Fatalf("pause disabled the account: %+v err=%v", got, err)
	}

	rec, data = env.do(t, http.MethodGet, fmt.Sprintf("/api/v1/user/pause/list?user_id=%d", u.ID), env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list pauses: %d %s", rec.Code, rec.Body.String())
	}
	var listed []model.UserPauseView
	if err := json.Unmarshal(data, &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != created.ID || listed[0].State != model.UserPauseStateActive ||
		listed[0].CreatedBy != env.admin.ID || listed[0].CreatedByName != env.admin.Username {
		t.Fatalf("listed pauses = %+v", listed)
	}

	rec, data = env.do(t, http.MethodPost, "/api/v1/user/pause/resume", env.token, map[string]any{"id": created.ID})
	if rec.Code != http.StatusOK {
		t.Fatalf("resume pause: %d %s", rec.Code, rec.Body.String())
	}
	var resumed model.UserPauseResumeResult
	if err := json.Unmarshal(data, &resumed); err != nil {
		t.Fatalf("decode resume: %v", err)
	}
	if resumed.Revoked != 1 || len(resumed.Pauses) != 1 || resumed.Pauses[0].State != model.UserPauseStateResumed ||
		resumed.Pauses[0].RevokedBy != env.admin.ID || resumed.Pauses[0].RevokedByName != env.admin.Username ||
		resumed.Pauses[0].RevokedAt <= 0 {
		t.Fatalf("resumed pause = %+v", resumed)
	}
	if active, err := op.UserPauseActive(env.ctx, u.ID, "", time.Now()); err != nil || active {
		t.Fatalf("resume left pause active: active=%v err=%v", active, err)
	}
	rec, data = env.do(t, http.MethodGet, fmt.Sprintf("/api/v1/user/pause/list?user_id=%d", u.ID), env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list after resume: %d %s", rec.Code, rec.Body.String())
	}
	listed = nil
	if err := json.Unmarshal(data, &listed); err != nil || len(listed) != 0 {
		t.Fatalf("default list after resume = %+v err=%v", listed, err)
	}
	rec, data = env.do(t, http.MethodGet, fmt.Sprintf("/api/v1/user/pause/list?user_id=%d&include_history=true", u.ID), env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("history list: %d %s", rec.Code, rec.Body.String())
	}
	listed = nil
	if err := json.Unmarshal(data, &listed); err != nil || len(listed) != 1 || listed[0].State != model.UserPauseStateResumed {
		t.Fatalf("history list = %+v err=%v", listed, err)
	}
}

func TestUserPauseAdminSessionAndValidation(t *testing.T) {
	env := setupUserPauseAdminEnv(t)
	u := env.newUser(t, "pause-session-admin", 10)

	rec, data := env.do(t, http.MethodPost, "/api/v1/user/pause", env.token, map[string]any{
		"user_id": u.ID, "scope": "session", "session_key": "thread:abcdef0123456789abcdef0123456789",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create session pause: %d %s", rec.Code, rec.Body.String())
	}
	var created userPauseCreateResponse
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatalf("decode session pause: %v", err)
	}
	if created.Scope != model.UserPauseScopeSession || created.SessionKey != "thread:abcdef0123456789abcdef0123456789" {
		t.Fatalf("session pause = %+v", created)
	}
	if active, err := op.UserPauseActive(env.ctx, u.ID, "thread:abcdef0123456789abcdef0123456789", time.Now()); err != nil || !active {
		t.Fatalf("matching session not paused: active=%v err=%v", active, err)
	}
	if active, err := op.UserPauseActive(env.ctx, u.ID, "thread:def", time.Now()); err != nil || active {
		t.Fatalf("session pause widened: active=%v err=%v", active, err)
	}
	rec, data = env.do(t, http.MethodPost, "/api/v1/user/pause/resume", env.token, map[string]any{
		"user_id": u.ID, "scope": "session", "session_key": "thread:abcdef0123456789abcdef0123456789",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("resume session pause: %d %s", rec.Code, rec.Body.String())
	}
	var resumed model.UserPauseResumeResult
	if err := json.Unmarshal(data, &resumed); err != nil || resumed.Revoked != 1 {
		t.Fatalf("resume session result = %+v err=%v", resumed, err)
	}

	for _, tc := range []struct {
		name string
		body map[string]any
		want int
	}{
		{"bad scope", map[string]any{"user_id": u.ID, "scope": "other"}, http.StatusBadRequest},
		{"session without key", map[string]any{"user_id": u.ID, "scope": "session"}, http.StatusBadRequest},
		{"user with key", map[string]any{"user_id": u.ID, "scope": "user", "session_key": "thread:abcdef0123456789abcdef0123456789"}, http.StatusBadRequest},
		{"unknown user", map[string]any{"user_id": 999999, "scope": "user"}, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, _ := env.do(t, http.MethodPost, "/api/v1/user/pause", env.token, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	rec, _ = env.do(t, http.MethodPost, "/api/v1/user/pause/resume", env.token, map[string]any{"id": 424242})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown pause resume status=%d want=404", rec.Code)
	}
}
