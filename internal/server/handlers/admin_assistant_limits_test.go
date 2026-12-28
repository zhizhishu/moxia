package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	assistant "github.com/zhizhishu/moxia/internal/admin/assistant"
)

type assistantChatGate struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	wg      sync.WaitGroup
}

func newAssistantChatGate() *assistantChatGate {
	return &assistantChatGate{started: make(chan struct{}, 32), release: make(chan struct{})}
}

func (g *assistantChatGate) unblock() {
	g.once.Do(func() { close(g.release) })
}

func (g *assistantChatGate) waitStarted(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-g.started:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %d/%d chat dispatches", i+1, n)
		}
	}
}

type assistantAsyncResult struct {
	rec *httptest.ResponseRecorder
}

func (g *assistantChatGate) launch(engine *gin.Engine, token, body string) chan assistantAsyncResult {
	done := make(chan assistantAsyncResult, 1)
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		done <- assistantAsyncResult{rec: assistantRequest(engine, http.MethodPost, "/api/v1/assistant/chat", token, body)}
	}()
	return done
}

func waitAssistantResult(t *testing.T, done chan assistantAsyncResult, wantStatus int) {
	t.Helper()
	select {
	case res := <-done:
		if res.rec.Code != wantStatus {
			t.Fatalf("status=%d want %d body=%s", res.rec.Code, wantStatus, res.rec.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for request completion")
	}
}

func assistantTimedChatRequest(t *testing.T, engine *gin.Engine, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func assistantChatLimiterSnapshot() (int, int) {
	assistantChatLimiter.mu.Lock()
	defer assistantChatLimiter.mu.Unlock()
	return assistantChatLimiter.active, len(assistantChatLimiter.byAdmin)
}

func stubAssistantChatGate(t *testing.T, gate *assistantChatGate) {
	t.Helper()
	stubAssistant(t,
		func(context.Context) ([]assistant.Target, error) { return make([]assistant.Target, 0), nil },
		func(context.Context, string, uint, bool) (assistant.Evidence, error) {
			return assistant.Evidence{Title: "fixture"}, nil
		},
		func(ctx context.Context, _ int, _, _ string, _ []assistant.Turn) (assistant.Completion, error) {
			gate.started <- struct{}{}
			select {
			case <-gate.release:
				return assistant.Completion{Reply: "ok"}, nil
			case <-ctx.Done():
				return assistant.Completion{}, ctx.Err()
			}
		},
	)
	t.Cleanup(func() {
		gate.unblock()
		gate.wg.Wait()
	})
}

func TestAdminAssistantPerAdminConcurrencyLimit(t *testing.T) {
	env := newAssistantTestEnv(t)
	gate := newAssistantChatGate()
	stubAssistantChatGate(t, gate)
	body := assistantValidChatBody(t)
	first := gate.launch(env.engine, env.adminJWT, body)
	second := gate.launch(env.engine, env.adminJWT, body)
	gate.waitStarted(t, 2)

	rec := assistantTimedChatRequest(t, env.engine, env.adminJWT, body)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("third concurrent chat for one admin: status=%d want 429 body=%s", rec.Code, rec.Body.String())
	}
	gate.unblock()
	waitAssistantResult(t, first, http.StatusOK)
	waitAssistantResult(t, second, http.StatusOK)
	if active, admins := assistantChatLimiterSnapshot(); active != 0 || admins != 0 {
		t.Fatalf("limiter state after completion: active=%d admins=%d", active, admins)
	}
	rec = assistantRequest(env.engine, http.MethodPost, "/api/v1/assistant/chat", env.adminJWT, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("slot not released: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminAssistantProcessConcurrencyLimit(t *testing.T) {
	env := newAssistantTestEnv(t)
	adminsNeeded := assistantChatGlobalLimit / assistantChatPerAdminLimit
	if adminsNeeded*assistantChatPerAdminLimit != assistantChatGlobalLimit || adminsNeeded < 2 {
		t.Fatalf("invalid limiter constants: global=%d perAdmin=%d", assistantChatGlobalLimit, assistantChatPerAdminLimit)
	}
	tokens := []string{env.adminJWT}
	for i := 1; i < adminsNeeded; i++ {
		tokens = append(tokens, env.newAdmin(t, fmt.Sprintf("assistant-admin-%d", i)))
	}
	extraToken := env.newAdmin(t, "assistant-admin-extra")
	gate := newAssistantChatGate()
	stubAssistantChatGate(t, gate)
	body := assistantValidChatBody(t)
	var pending []chan assistantAsyncResult
	for _, token := range tokens {
		pending = append(pending, gate.launch(env.engine, token, body))
		pending = append(pending, gate.launch(env.engine, token, body))
	}
	if len(pending) != assistantChatGlobalLimit {
		t.Fatalf("launched %d chats, want %d", len(pending), assistantChatGlobalLimit)
	}
	gate.waitStarted(t, len(pending))

	rec := assistantTimedChatRequest(t, env.engine, extraToken, body)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("chat beyond process limit: status=%d want 429 body=%s", rec.Code, rec.Body.String())
	}
	gate.unblock()
	for _, done := range pending {
		waitAssistantResult(t, done, http.StatusOK)
	}
	if active, admins := assistantChatLimiterSnapshot(); active != 0 || admins != 0 {
		t.Fatalf("limiter state after completion: active=%d admins=%d", active, admins)
	}
	rec = assistantRequest(env.engine, http.MethodPost, "/api/v1/assistant/chat", extraToken, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("process slots not released: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminAssistantPropagatesContextDeadlineAndCancellation(t *testing.T) {
	env := newAssistantTestEnv(t)
	var listDeadline, buildDeadline, completeDeadline, completeCanceled bool
	stubAssistant(t,
		func(ctx context.Context) ([]assistant.Target, error) {
			_, listDeadline = ctx.Deadline()
			return make([]assistant.Target, 0), nil
		},
		func(ctx context.Context, _ string, _ uint, _ bool) (assistant.Evidence, error) {
			_, buildDeadline = ctx.Deadline()
			return assistant.Evidence{}, nil
		},
		func(ctx context.Context, _ int, _, _ string, _ []assistant.Turn) (assistant.Completion, error) {
			_, completeDeadline = ctx.Deadline()
			completeCanceled = ctx.Err() != nil
			if err := ctx.Err(); err != nil {
				return assistant.Completion{}, err
			}
			return assistant.Completion{Reply: "ok"}, nil
		},
	)
	if rec := assistantRequest(env.engine, http.MethodGet, "/api/v1/assistant/targets", env.adminJWT, ""); rec.Code != http.StatusOK {
		t.Fatalf("targets status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := assistantRequest(env.engine, http.MethodPost, "/api/v1/assistant/context", env.adminJWT, `{"scope":"overview"}`); rec.Code != http.StatusOK {
		t.Fatalf("context status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := assistantRequest(env.engine, http.MethodPost, "/api/v1/assistant/chat", env.adminJWT, assistantValidChatBody(t)); rec.Code != http.StatusOK {
		t.Fatalf("chat status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !listDeadline || !buildDeadline || !completeDeadline {
		t.Fatalf("assistant calls must receive a deadline: list=%v build=%v complete=%v", listDeadline, buildDeadline, completeDeadline)
	}
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{
		{"targets", assistantTargetsTimeout},
		{"context", assistantContextTimeout},
		{"chat", assistantChatTimeout},
	} {
		if tc.timeout <= 0 || tc.timeout > 2*time.Minute {
			t.Fatalf("%s timeout out of range: %v", tc.name, tc.timeout)
		}
	}

	reqCtx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/chat", strings.NewReader(assistantValidChatBody(t)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.adminJWT)
	req = req.WithContext(reqCtx)
	rec := httptest.NewRecorder()
	env.engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestTimeout {
		t.Fatalf("canceled chat status=%d want 408 body=%s", rec.Code, rec.Body.String())
	}
	if !completeCanceled {
		t.Fatal("request cancellation was not propagated to Complete")
	}
	if active, admins := assistantChatLimiterSnapshot(); active != 0 || admins != 0 {
		t.Fatalf("canceled chat leaked slots: active=%d admins=%d", active, admins)
	}
}
