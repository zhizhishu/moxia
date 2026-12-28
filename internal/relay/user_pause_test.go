package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const pauseRelayModel = "pause-relay-model"

func setupRelayPauseDB(t *testing.T) context.Context {
	t.Helper()
	ctx := setupRelayErrorDB(t)
	if err := db.GetDB().AutoMigrate(&model.UserPause{}); err != nil {
		t.Fatalf("auto migrate user pause: %v", err)
	}
	if err := op.UserPauseRefreshCache(ctx); err != nil {
		t.Fatalf("refresh user pause cache: %v", err)
	}
	return ctx
}

func newPauseRelayUser(t *testing.T, ctx context.Context, name string) model.User {
	t.Helper()
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: name, Password: "test-password", Role: model.UserRoleUser,
		Status: model.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

func newPauseRelayFixture(t *testing.T, ctx context.Context) (model.User, model.APIKey, *gateUpstream, *gin.Engine) {
	t.Helper()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	user := newPauseRelayUser(t, ctx, "pause-user-"+suffix)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-moxia-pause-"+suffix)
	plan := seedRequestLimitPlan(t, ctx, user.ID, key.ID, "pause-plan-"+suffix, 0)
	upstream := newGateUpstream(t, http.StatusOK, 0)
	channel := createPathTestChannel(t, ctx, "pause-channel-"+suffix, outbound.OutboundTypeOpenAIChat, upstream.URL, pauseRelayModel, nil)
	bindPlanRouteChannel(t, ctx, plan, pauseRelayModel, channel.ID)
	router := requestLimitGateRouter("/unused", func(c *gin.Context) { c.Status(http.StatusOK) })
	return user, key, upstream, router
}

func postPauseRelay(t *testing.T, router *gin.Engine, secret string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"model":"` + pauseRelayModel + `","messages":[{"role":"user","content":"ping"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestRelayUserPauseBlocksEgressAndResumeDoesNotReplay(t *testing.T) {
	ctx := setupRelayPauseDB(t)
	user, key, upstream, router := newPauseRelayFixture(t, ctx)
	now := time.Now()

	row, err := op.UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser, Reason: "test",
	}, 1, "admin", now)
	if err != nil {
		t.Fatalf("create user pause: %v", err)
	}
	rec := postPauseRelay(t, router, key.APIKey, map[string]string{"Session-Id": "sess-a", "X-Request-Id": "req-1"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), userPauseRejectCode) {
		t.Fatalf("paused request must be 403 %s, got %d: %s", userPauseRejectCode, rec.Code, rec.Body.String())
	}
	if hits := upstream.hitCount(); hits != 0 {
		t.Fatalf("paused request reached upstream %d times", hits)
	}
	if got, err := op.UserGet(user.ID); err != nil || got.Balance != 10 || got.Status != model.UserStatusActive {
		t.Fatalf("paused request changed account/billing: %+v err=%v", got, err)
	}

	// Resume lifts the pause for new requests only; the rejected request is not
	// replayed or queued by resume.
	if _, err := op.UserPauseResume(ctx, model.UserPauseResumeRequest{ID: row.ID}, 2, "resumer", now.Add(time.Second)); err != nil {
		t.Fatalf("resume: %v", err)
	}
	rec = postPauseRelay(t, router, key.APIKey, map[string]string{"Session-Id": "sess-a", "X-Request-Id": "req-2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("resumed request must succeed, got %d: %s", rec.Code, rec.Body.String())
	}
	if hits := upstream.hitCount(); hits != 1 {
		t.Fatalf("upstream hits after resume = %d, want exactly 1 (no replay)", hits)
	}
}

func TestRelaySessionPauseDoesNotWidenAndUserPauseIgnoresIDSwap(t *testing.T) {
	ctx := setupRelayPauseDB(t)
	user, key, upstream, router := newPauseRelayFixture(t, ctx)
	now := time.Now()

	sessionKey := hashRouteSessionKey("codex-session", "sess-a")
	row, err := op.UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeSession, SessionKey: sessionKey,
	}, 1, "admin", now)
	if err != nil {
		t.Fatalf("create session pause: %v", err)
	}
	rec := postPauseRelay(t, router, key.APIKey, map[string]string{"Session-Id": "sess-a"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), userPauseRejectCode) {
		t.Fatalf("paused session must be 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if hits := upstream.hitCount(); hits != 0 {
		t.Fatalf("paused session reached upstream %d times", hits)
	}
	// A different session id (or no session id) is a different session and must
	// not be rejected by a session-scope pause.
	for i, headers := range []map[string]string{
		{"Session-Id": "sess-b"},
		{"X-Request-Id": "req-other"},
	} {
		rec = postPauseRelay(t, router, key.APIKey, headers)
		if rec.Code != http.StatusOK {
			t.Fatalf("session pause widened to %v: %d %s", headers, rec.Code, rec.Body.String())
		}
		if hits := upstream.hitCount(); hits != i+1 {
			t.Fatalf("upstream hits = %d, want %d", hits, i+1)
		}
	}
	if _, err := op.UserPauseResume(ctx, model.UserPauseResumeRequest{ID: row.ID}, 2, "resumer", now.Add(time.Second)); err != nil {
		t.Fatalf("resume session pause: %v", err)
	}

	// User-scope pause is keyed on server user_id: swapping session/request ids
	// and even using another API key of the same user cannot bypass it.
	if _, err := op.UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser,
	}, 1, "admin", now); err != nil {
		t.Fatalf("create user pause: %v", err)
	}
	secondKey := seedRequestLimitKey(t, ctx, user.ID, "sk-moxia-pause-swap-"+fmt.Sprintf("%d", time.Now().UnixNano()))
	rec = postPauseRelay(t, router, secondKey.APIKey, map[string]string{
		"Session-Id": "sess-c", "X-Request-Id": "req-c", "X-Client-Request-Id": "client-c",
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), userPauseRejectCode) {
		t.Fatalf("user pause bypassed by id/key swap: %d %s", rec.Code, rec.Body.String())
	}
	if hits := upstream.hitCount(); hits != 2 {
		t.Fatalf("swapped-id paused request reached upstream, hits=%d", hits)
	}
}

func TestRelayPauseExpiryAndScheduledStart(t *testing.T) {
	ctx := setupRelayPauseDB(t)
	user, key, upstream, router := newPauseRelayFixture(t, ctx)
	now := time.Now()

	// Expired pause must not block.
	if _, err := op.UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser,
		StartAt: now.Add(-10 * time.Second).Unix(), ExpiresAt: now.Add(-5 * time.Second).Unix(),
	}, 1, "admin", now); err != nil {
		t.Fatalf("create expired pause: %v", err)
	}
	rec := postPauseRelay(t, router, key.APIKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expired pause blocked request: %d %s", rec.Code, rec.Body.String())
	}
	// Scheduled pause not yet started must not block.
	if _, err := op.UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser, StartAt: now.Add(time.Hour).Unix(),
	}, 1, "admin", now); err != nil {
		t.Fatalf("create scheduled pause: %v", err)
	}
	rec = postPauseRelay(t, router, key.APIKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scheduled pause blocked before start: %d %s", rec.Code, rec.Body.String())
	}
	// Active pause with future expiry blocks.
	if _, err := op.UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser, ExpiresAt: now.Add(time.Hour).Unix(),
	}, 1, "admin", now); err != nil {
		t.Fatalf("create active pause: %v", err)
	}
	rec = postPauseRelay(t, router, key.APIKey, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("active pause must block: %d %s", rec.Code, rec.Body.String())
	}
	if hits := upstream.hitCount(); hits != 2 {
		t.Fatalf("upstream hits = %d, want 2 (only non-paused requests)", hits)
	}
}

func TestPauseStopsDispatchAndRescue(t *testing.T) {
	ctx := setupRelayPauseDB(t)
	user := newPauseRelayUser(t, ctx, "pause-dispatch")
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
	c.Set("request_type", "openai")
	c.Set("user_id", user.ID)
	c.Set("api_key_id", 1)
	state := newRequestState("pause-model", "chat", user.ID, 1)
	h := &relayHandlerPhases{
		c: c, apiKeyID: 1, userID: user.ID, requestModel: "pause-model",
		requestState: state, clientSessionKey: hashRouteSessionKey("thread", "xyz"),
	}
	h.installDispatchGuard()
	g := dispatchGuard(c)
	if g == nil || g.scope.UserID != user.ID {
		t.Fatalf("dispatch guard scope = %+v", g)
	}
	if snap := GetRequestStateSnapshotForUser(user.ID, true); len(snap) != 1 || snap[0].ClientSessionKey != hashRouteSessionKey("thread", "xyz") {
		t.Fatalf("admin snapshot missing session key: %+v", snap)
	}
	if pub := RedactRequestState(state, false); pub.ClientSessionKey != "" {
		t.Fatalf("public projection leaked session key: %+v", pub)
	}

	// Pause arrives after the request was admitted but before its next attempt.
	if _, err := op.UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser,
	}, 1, "admin", time.Now()); err != nil {
		t.Fatalf("create pause: %v", err)
	}
	if h.dispatchPrincipalCurrent() {
		t.Fatal("paused principal passed rescue pre-check")
	}
	if h.lastErr != errRescuePlanRevoked || h.fatalClientErr != errRescuePlanRevoked {
		t.Fatalf("rescue pre-check errors = %v/%v", h.lastErr, h.fatalClientErr)
	}
	canceled := false
	g.mu.Lock()
	g.cancel = func() { canceled = true }
	g.denied = false
	g.mu.Unlock()
	err := g.authorizeDispatch(context.Background(), &relayAttempt{}, "pause-model")
	if !errors.Is(err, errRescuePlanRevoked) || !canceled || !g.denied {
		t.Fatalf("send boundary denial: err=%v canceled=%v denied=%v", err, canceled, g.denied)
	}
	if scope := originalDispatchScope(c, 1, user.ID, "pause-model", routeGroupResult{}, nil); scope == nil || scope.UserID != 0 {
		t.Fatalf("paused original scope must be invalid, got %+v", scope)
	}
}

func TestCancelPausedRequestsTargetsUserAndSession(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	const userID, otherID = 77, 88
	var canceledA, canceledB, canceledUnbound, canceledOther bool
	sA := newRequestStateWithNames("m", "chat", userID, 1, requestOwnerNames{}, func() { canceledA = true })
	sA.bindClientSessionKey(hashRouteSessionKey("thread", "a"))
	sB := newRequestStateWithNames("m", "chat", userID, 1, requestOwnerNames{}, func() { canceledB = true })
	sB.bindClientSessionKey(hashRouteSessionKey("thread", "b"))
	newRequestStateWithNames("m", "chat", userID, 1, requestOwnerNames{}, func() { canceledUnbound = true })
	other := newRequestStateWithNames("m", "chat", otherID, 1, requestOwnerNames{}, func() { canceledOther = true })
	other.bindClientSessionKey(hashRouteSessionKey("thread", "a"))

	if n := CancelPausedRequests(userID, hashRouteSessionKey("thread", "a")); n != 1 {
		t.Fatalf("session cancel count = %d, want 1", n)
	}
	if !canceledA || canceledB || canceledUnbound || canceledOther {
		t.Fatalf("session cancel scope wrong: a=%v b=%v unbound=%v other=%v", canceledA, canceledB, canceledUnbound, canceledOther)
	}
	if n := CancelPausedRequests(userID, hashRouteSessionKey("thread", "a")); n != 0 {
		t.Fatalf("repeat session cancel = %d, want 0", n)
	}
	if n := CancelPausedRequests(userID, ""); n != 2 {
		t.Fatalf("user cancel count = %d, want 2 (session-b + unbound)", n)
	}
	if !canceledB || !canceledUnbound || canceledOther {
		t.Fatalf("user cancel scope wrong: b=%v unbound=%v other=%v", canceledB, canceledUnbound, canceledOther)
	}
}

func TestRejectPausedRelayRequestGate(t *testing.T) {
	ctx := setupRelayPauseDB(t)
	user := newPauseRelayUser(t, ctx, "pause-gate")
	if _, err := op.UserPauseCreate(ctx, model.UserPauseCreateRequest{
		UserID: user.ID, Scope: model.UserPauseScopeUser,
	}, 1, "admin", time.Now()); err != nil {
		t.Fatalf("create pause: %v", err)
	}
	gin.SetMode(gin.TestMode)
	newContext := func() (*httptest.ResponseRecorder, *gin.Context) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
		return rec, c
	}
	req := &transformermodel.InternalLLMRequest{Model: pauseRelayModel}
	rec, c := newContext()
	if !rejectPausedRelayRequest(c, inbound.InboundTypeOpenAIChat, req, user.ID, "sess", true) {
		t.Fatal("paused gate must reject public request")
	}
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), userPauseRejectCode) {
		t.Fatalf("gate response = %d %s", rec.Code, rec.Body.String())
	}
	// Channel tests and identity-less invocations are not widened.
	if rejectPausedRelayRequest(c, inbound.InboundTypeOpenAIChat, req, user.ID, "sess", false) {
		t.Fatal("channel test must not be paused")
	}
	if rejectPausedRelayRequest(c, inbound.InboundTypeOpenAIChat, req, 0, "sess", true) {
		t.Fatal("identity-less request must not be paused")
	}
}
