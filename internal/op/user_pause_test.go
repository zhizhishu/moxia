package op

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func setupUserPauseTest(t *testing.T) context.Context {
	t.Helper()
	ctx := setupUserTest(t)
	if err := db.GetDB().AutoMigrate(&model.UserPause{}); err != nil {
		t.Fatalf("auto migrate user pause: %v", err)
	}
	resetUserPauseCacheForTest()
	t.Cleanup(resetUserPauseCacheForTest)
	return ctx
}

func createPauseTestUser(t *testing.T, ctx context.Context, name string) model.User {
	t.Helper()
	user, err := UserCreate(model.UserCreateRequest{
		Username: name, Password: "test-password", Role: model.UserRoleUser,
		Status: model.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func TestUserPauseManualResumeAndAudit(t *testing.T) {
	ctx := setupUserPauseTest(t)
	user := createPauseTestUser(t, ctx, "pause-manual")
	other := createPauseTestUser(t, ctx, "pause-other")
	now := time.Unix(1_800_000_000, 0)

	row, err := UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser, Reason: "  manual  ",
	}, 7, "admin", now)
	if err != nil {
		t.Fatalf("create pause: %v", err)
	}
	if row.ID == 0 || row.CreatedBy != 7 || row.CreatedByName != "admin" ||
		row.CreatedAt != now.Unix() || row.StartAt != now.Unix() || row.Reason != "manual" {
		t.Fatalf("unexpected pause audit row: %+v", row)
	}
	for _, sessionKey := range []string{"", "session-a", "session-b"} {
		active, err := UserPauseActive(ctx, user.ID, sessionKey, now)
		if err != nil || !active {
			t.Fatalf("user pause must block session %q: active=%v err=%v", sessionKey, active, err)
		}
	}
	if active, err := UserPauseActive(ctx, other.ID, "session-a", now); err != nil || active {
		t.Fatalf("pause leaked to another user: active=%v err=%v", active, err)
	}
	// Pause is not account disabling.
	if got, err := UserGet(user.ID); err != nil || got.Status != model.UserStatusActive {
		t.Fatalf("pause changed account status: %+v err=%v", got, err)
	}
	views, err := UserPauseList(ctx, user.ID, false, now)
	if err != nil || len(views) != 1 || views[0].State != model.UserPauseStateActive || !views[0].Active ||
		views[0].CreatedBy != 7 || views[0].CreatedByName != "admin" {
		t.Fatalf("list after create = %+v err=%v", views, err)
	}

	resumedAt := now.Add(time.Minute)
	res, err := UserPauseResume(ctx, model.UserPauseResumeRequest{ID: row.ID}, 9, "resumer", resumedAt)
	if err != nil || res.Revoked != 1 || len(res.Pauses) != 1 {
		t.Fatalf("resume = %+v err=%v", res, err)
	}
	if res.Pauses[0].State != model.UserPauseStateResumed || res.Pauses[0].RevokedBy != 9 ||
		res.Pauses[0].RevokedByName != "resumer" || res.Pauses[0].RevokedAt != resumedAt.Unix() {
		t.Fatalf("resume audit = %+v", res.Pauses[0])
	}
	if active, err := UserPauseActive(ctx, user.ID, "session-a", resumedAt); err != nil || active {
		t.Fatalf("resumed pause still blocks: active=%v err=%v", active, err)
	}
	again, err := UserPauseResume(ctx, model.UserPauseResumeRequest{ID: row.ID}, 9, "resumer", resumedAt.Add(time.Minute))
	if err != nil || again.Revoked != 0 {
		t.Fatalf("idempotent resume = %+v err=%v", again, err)
	}
	history, err := UserPauseList(ctx, user.ID, true, resumedAt.Add(time.Minute))
	if err != nil || len(history) != 1 || history[0].State != model.UserPauseStateResumed {
		t.Fatalf("history = %+v err=%v", history, err)
	}
}

func TestUserPauseScheduledExpiryAndRestart(t *testing.T) {
	ctx := setupUserPauseTest(t)
	user := createPauseTestUser(t, ctx, "pause-scheduled")
	now := time.Unix(1_800_000_000, 0)
	start := now.Add(time.Minute).Unix()
	expires := now.Add(2 * time.Minute).Unix()

	row, err := UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser, StartAt: start, ExpiresAt: expires,
	}, 1, "admin", now)
	if err != nil {
		t.Fatalf("create scheduled pause: %v", err)
	}
	if state := model.UserPauseStateAt(row, now.Unix()); state != model.UserPauseStateScheduled {
		t.Fatalf("state before start = %q", state)
	}
	if active, _ := UserPauseActive(ctx, user.ID, "", now); active {
		t.Fatal("scheduled pause must not block before start_at")
	}
	activeAt := time.Unix(start+1, 0)
	if active, err := UserPauseActive(ctx, user.ID, "", activeAt); err != nil || !active {
		t.Fatalf("scheduled pause must block after start: active=%v err=%v", active, err)
	}
	// Restart: a cold process reloads non-revoked rows from the database.
	resetUserPauseCacheForTest()
	if active, err := UserPauseActive(ctx, user.ID, "", activeAt); err != nil || !active {
		t.Fatalf("pause must survive restart: active=%v err=%v", active, err)
	}
	// Expiry is derived at match time; no background timer is required.
	if active, err := UserPauseActive(ctx, user.ID, "", time.Unix(expires, 0)); err != nil || active {
		t.Fatalf("expired pause must not block: active=%v err=%v", active, err)
	}
	views, err := UserPauseList(ctx, user.ID, false, time.Unix(expires, 0))
	if err != nil || len(views) != 0 {
		t.Fatalf("expired item in active list: %+v err=%v", views, err)
	}
	views, err = UserPauseList(ctx, user.ID, true, time.Unix(expires, 0))
	if err != nil || len(views) != 1 || views[0].State != model.UserPauseStateExpired || views[0].Active {
		t.Fatalf("expired listing = %+v err=%v", views, err)
	}
}

func TestUserPauseSessionScopeAndIDSwap(t *testing.T) {
	ctx := setupUserPauseTest(t)
	user := createPauseTestUser(t, ctx, "pause-session")
	now := time.Unix(1_800_000_000, 0)

	sessionRow, err := UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeSession, SessionKey: "thread:abcdef0123456789abcdef0123456789",
	}, 1, "admin", now)
	if err != nil {
		t.Fatalf("create session pause: %v", err)
	}
	if active, err := UserPauseActive(ctx, user.ID, "thread:abcdef0123456789abcdef0123456789", now); err != nil || !active {
		t.Fatalf("matching session must be blocked: active=%v err=%v", active, err)
	}
	// Changing the session id or omitting it must not widen the session pause to
	// the rest of the user's traffic.
	for _, key := range []string{"", "thread:def", "codex-session:abc"} {
		if active, err := UserPauseActive(ctx, user.ID, key, now); err != nil || active {
			t.Fatalf("session pause widened to %q: active=%v err=%v", key, active, err)
		}
	}
	// User scope still blocks every session id (swapping ids cannot bypass it).
	if _, err := UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser,
	}, 2, "admin2", now); err != nil {
		t.Fatalf("create user pause: %v", err)
	}
	for _, key := range []string{"", "thread:abcdef0123456789abcdef0123456789", "thread:def", "anything"} {
		if active, err := UserPauseActive(ctx, user.ID, key, now); err != nil || !active {
			t.Fatalf("user pause bypassed by session %q: active=%v err=%v", key, active, err)
		}
	}
	// Resuming only the session leaves the user-scope pause in force.
	res, err := UserPauseResume(ctx, model.UserPauseResumeRequest{
		UserID: user.ID, Scope: model.UserPauseScopeSession, SessionKey: "thread:abcdef0123456789abcdef0123456789",
	}, 3, "admin3", now.Add(time.Second))
	if err != nil || res.Revoked != 1 || res.Pauses[0].ID != sessionRow.ID {
		t.Fatalf("session resume = %+v err=%v", res, err)
	}
	if active, _ := UserPauseActive(ctx, user.ID, "thread:abcdef0123456789abcdef0123456789", now.Add(time.Second)); !active {
		t.Fatal("session resume lifted the user-scope pause")
	}
	// Resuming all remaining pauses for the user lifts the user-scope pause.
	res, err = UserPauseResume(ctx, model.UserPauseResumeRequest{UserID: user.ID}, 3, "admin3", now.Add(2*time.Second))
	if err != nil || res.Revoked != 1 {
		t.Fatalf("user resume = %+v err=%v", res, err)
	}
	if active, _ := UserPauseActive(ctx, user.ID, "thread:abcdef0123456789abcdef0123456789", now.Add(2*time.Second)); active {
		t.Fatal("user resume left a pause active")
	}
}

func TestUserPauseValidation(t *testing.T) {
	for _, prefix := range []string{"user", "safety-identifier", "prompt-cache", "trace", "codex-installation", "request-fingerprint"} {
		if ReliablePauseSession(prefix + ":" + strings.Repeat("a", 32)) {
			t.Fatalf("accepted broad or volatile session scope: %s", prefix)
		}
	}
	ctx := setupUserPauseTest(t)
	user := createPauseTestUser(t, ctx, "pause-validation")
	now := time.Unix(1_800_000_000, 0)
	cases := []struct {
		name string
		req  model.UserPauseCreateRequest
		want error
	}{
		{"missing user", model.UserPauseCreateRequest{Scope: model.UserPauseScopeUser}, ErrUserPauseInvalid},
		{"bad scope", model.UserPauseCreateRequest{UserID: user.ID, Scope: "other"}, ErrUserPauseInvalid},
		{"session missing key", model.UserPauseCreateRequest{UserID: user.ID, Scope: model.UserPauseScopeSession}, ErrUserPauseInvalid},
		{"user with key", model.UserPauseCreateRequest{UserID: user.ID, Scope: model.UserPauseScopeUser, SessionKey: "thread:a"}, ErrUserPauseInvalid},
		{"expires before start", model.UserPauseCreateRequest{UserID: user.ID, Scope: model.UserPauseScopeUser, StartAt: now.Unix(), ExpiresAt: now.Unix()}, ErrUserPauseInvalid},
		{"negative start", model.UserPauseCreateRequest{UserID: user.ID, Scope: model.UserPauseScopeUser, StartAt: -1}, ErrUserPauseInvalid},
		{"negative expires", model.UserPauseCreateRequest{UserID: user.ID, Scope: model.UserPauseScopeUser, ExpiresAt: -1}, ErrUserPauseInvalid},
		{"long session key", model.UserPauseCreateRequest{UserID: user.ID, Scope: model.UserPauseScopeSession, SessionKey: strings.Repeat("x", 129)}, ErrUserPauseInvalid},
		{"unknown user", model.UserPauseCreateRequest{UserID: 999999, Scope: model.UserPauseScopeUser}, ErrUserPauseUserNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := UserPauseCreate(ctx, tc.req, 1, "admin", now); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		req  model.UserPauseResumeRequest
		want error
	}{
		{"empty target", model.UserPauseResumeRequest{}, ErrUserPauseInvalid},
		{"session without key", model.UserPauseResumeRequest{UserID: user.ID, Scope: model.UserPauseScopeSession}, ErrUserPauseInvalid},
		{"user with key", model.UserPauseResumeRequest{UserID: user.ID, Scope: model.UserPauseScopeUser, SessionKey: "thread:a"}, ErrUserPauseInvalid},
		{"missing id", model.UserPauseResumeRequest{ID: 424242}, ErrUserPauseNotFound},
	} {
		t.Run("resume/"+tc.name, func(t *testing.T) {
			if _, err := UserPauseResume(ctx, tc.req, 1, "admin", now); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}
