package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/server/auth"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Seed the same request-state store that the view=2 handler subscribes to.
// Each user calls a real, API-key-authenticated relay route; only the synthetic
// upstream is replaced. A unique model avoids old rows from another test or
// another -count iteration satisfying the visibility assertions.
func seedLiveViewRows(t *testing.T, ctx context.Context) (model.User, model.User, string, map[int]uint64) {
	t.Helper()
	create := func(name string, role model.UserRole) model.User {
		t.Helper()
		u, err := op.UserCreate(model.UserCreateRequest{
			Username: name, Password: "fixture-live-view-password",
			Role: role, Status: model.UserStatusActive, Balance: 100,
		}, ctx)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	admin := create("view-fixture-admin", model.UserRoleAdmin)
	user := create("view-fixture-user", model.UserRoleUser)
	modelName := "view-fixture-" + uuid.NewString()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"fixture-view","object":"chat.completion","model":"` + modelName +
			`","choices":[{"index":0,"message":{"role":"assistant","content":"fixture answer"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()
	channel := model.Channel{
		Name: channelNameForLiveFixture, Model: modelName, Enabled: true, Priority: 1,
		Type: outbound.OutboundTypeOpenAIChat, DisableCircuitBreaker: true,
		BaseUrls: []model.BaseUrl{{URL: upstream.URL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-local-upstream-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	engine := gin.New()
	engine.POST("/v1/chat/completions", middleware.APIKeyAuth(), chat)
	for _, owner := range []model.User{admin, user} {
		key := model.APIKey{UserID: owner.ID, Name: "view fixture", APIKey: auth.GenerateAPIKey(), Enabled: true}
		if err := op.APIKeyCreate(&key, ctx); err != nil {
			t.Fatal(err)
		}
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"`+modelName+`","messages":[{"role":"user","content":"live view fixture"}]}`)).WithContext(callCtx)
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		cancel()
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "fixture answer") {
			t.Fatalf("seed relay user=%d: HTTP %d %s", owner.ID, rec.Code, rec.Body.String())
		}
	}

	ids := make(map[int]uint64)
	for _, row := range relay.GetRequestStateSnapshot() {
		if row.Model != modelName {
			continue
		}
		if row.Status != "success" || row.RowVersion == 0 || len(row.Attempts) == 0 ||
			row.TargetChannel != channelNameForLiveFixture || ids[row.UserID] != 0 {
			t.Fatalf("fixture did not register a distinct, diagnostic-bearing terminal row: %+v", row)
		}
		ids[row.UserID] = row.ID
	}
	if len(ids) != 2 || ids[admin.ID] == 0 || ids[user.ID] == 0 || ids[admin.ID] == ids[user.ID] {
		t.Fatalf("expected real rows of two distinct owners, got %+v", ids)
	}
	return admin, user, modelName, ids
}

func TestLiveViewReconnectStartsNewScopedEpoch(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	withLiveHeartbeat(t, 20*time.Millisecond)
	admin, user, modelName, ids := seedLiveViewRows(t, ctx)
	query := "model=" + modelName
	staleAdminTicket := mintStreamTicket(t, admin, query)
	open := func(token string, expected []int, diagnostics, demote bool) string {
		t.Helper()
		request, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		rec := &replayRevocationRecorder{countingRecorder: newCountingRecorder()}
		var bodyAtDemotion string
		rec.afterFlush = func(body string) {
			if !strings.Contains(body, `"kind":"ready"`) {
				return
			}
			if !demote {
				cancel()
				return
			}
			if bodyAtDemotion == "" {
				// Synchronous with the flushed ready barrier: both authorized
				// rows were delivered before demotion, not while changing roles.
				bodyAtDemotion = body
				role := model.UserRoleUser
				patchLiveStreamUser(t, ctx, model.UserPatchRequest{ID: admin.ID, Role: &role})
			}
		}
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream-state?view=2&token="+token, nil).WithContext(request)
		LogStreamSSE(c)
		body := rec.text()
		if demote {
			suffix, ok := strings.CutPrefix(body, bodyAtDemotion)
			if bodyAtDemotion == "" || !ok || suffix != "event: resync\ndata: {}\n\n" || request.Err() != nil {
				t.Fatalf("demotion must end the old epoch before sending another data frame, got suffix=%q err=%v", suffix, request.Err())
			}
			body = bodyAtDemotion
		}
		var epoch string
		var watermark uint64
		ready := false
		want := make(map[int]bool, len(expected))
		for _, ownerID := range expected {
			want[ownerID] = true
		}
		seen := make(map[int]bool)
		for _, line := range strings.Split(body, "\n") {
			raw, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var f liveViewFrame
			if err := json.Unmarshal([]byte(raw), &f); err != nil {
				t.Fatal(err)
			}
			if watermark == 0 {
				if f.Kind != "reset" || f.Epoch == "" {
					t.Fatalf("invalid initial reset: %+v", f)
				}
				epoch = f.Epoch
			}
			watermark++
			if f.Epoch != epoch || f.Watermark != watermark || f.ServerNowMs <= 0 || len(f.Rows) > liveViewBatchSize {
				t.Fatalf("frame metadata = %+v", f)
			}
			for _, row := range f.Rows {
				if ready || f.Kind != "snapshot" || !want[row.UserID] || seen[row.UserID] ||
					row.ID != ids[row.UserID] || row.Status != "success" || row.Model != modelName {
					t.Fatalf("unexpected scoped snapshot row: %+v", row)
				}
				if diagnostics {
					if len(row.Attempts) == 0 || row.TargetChannel != channelNameForLiveFixture {
						t.Fatalf("admin lost the seeded diagnostic: %+v", row)
					}
				} else if row.Sending || len(row.Attempts) > 0 || row.TargetChannel != "" || row.Error != "" {
					t.Fatalf("unexpected ordinary-user projection: %+v", row)
				}
				seen[row.UserID] = true
			}
			ready = ready || f.Kind == "ready"
		}
		if !ready || len(seen) != len(want) {
			t.Fatalf("missing ready barrier or authorized rows: got %v want %v body=%s", seen, want, body)
		}
		return epoch
	}
	// Ordinary user reconnects twice with distinct epochs and sees exactly one
	// of the two seeded rows. The admin then sees both before being demoted.
	first := open(mintStreamTicket(t, user, query), []int{user.ID}, false, false)
	second := open(mintStreamTicket(t, user, query), []int{user.ID}, false, false)
	adminEpoch := open(mintStreamTicket(t, admin, query), []int{admin.ID, user.ID}, true, true)
	// A previously issued admin ticket cannot resurrect global privilege; a
	// fresh ticket after demotion must likewise see only the actor's own row.
	stale := open(staleAdminTicket, []int{admin.ID}, false, false)
	admin.Role = model.UserRoleUser
	fresh := open(mintStreamTicket(t, admin, query), []int{admin.ID}, false, false)
	epochs := map[string]bool{first: true, second: true, adminEpoch: true, stale: true, fresh: true}
	if len(epochs) != 5 {
		t.Fatal("replacement connection reused its scoped epoch")
	}
}

const channelNameForLiveFixture = "view-fixture-private-channel"
