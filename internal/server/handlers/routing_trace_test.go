package handlers

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay"
)

type routingTraceStub struct {
	mu           sync.Mutex
	isAdmin      bool
	valid        bool
	revoked      []string
	subscribes   int
	snapshotArgs [][2]int
	traces       chan relay.RoutingTrace
	unsubscribed chan struct{}
	unsubOnce    sync.Once
}

func newRoutingTraceStub(isAdmin, valid bool) *routingTraceStub {
	return &routingTraceStub{isAdmin: isAdmin, valid: valid, traces: make(chan relay.RoutingTrace, 4), unsubscribed: make(chan struct{})}
}

func (s *routingTraceStub) deps() routingTraceDeps {
	return routingTraceDeps{
		verifyToken: func(string) (bool, bool) { return s.isAdmin, s.valid },
		revokeToken: func(token string) {
			s.mu.Lock()
			s.revoked = append(s.revoked, token)
			s.mu.Unlock()
		},
		subscribe: func(context.Context) <-chan relay.RoutingTrace {
			s.mu.Lock()
			s.subscribes++
			s.mu.Unlock()
			return s.traces
		},
		unsubscribe: func(<-chan relay.RoutingTrace) { s.unsubOnce.Do(func() { close(s.unsubscribed) }) },
		snapshot: func(userID int, limit int) relay.RoutingSnapshot {
			s.mu.Lock()
			s.snapshotArgs = append(s.snapshotArgs, [2]int{userID, limit})
			s.mu.Unlock()
			return relay.RoutingSnapshot{}
		},
	}
}

func (s *routingTraceStub) state() ([]string, int, [][2]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.revoked...), s.subscribes, append([][2]int(nil), s.snapshotArgs...)
}

func newRoutingTestContext(target string) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, target, nil)
	return ctx, recorder
}

func readRoutingSSEFrame(t *testing.T, reader *bufio.Reader) (string, string) {
	t.Helper()
	event, data := "", ""
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read routing stream: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			return event, data
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		}
	}
}

func TestRoutingSnapshotRejectsInvalidQuery(t *testing.T) {
	for _, target := range []string{"?user_id=abc", "?user_id=-1", "?limit=abc"} {
		ctx, recorder := newRoutingTestContext("/api/v1/routing/snapshot" + target)
		called := false
		source := func(int, int) relay.RoutingSnapshot { called = true; return relay.RoutingSnapshot{} }
		serveRoutingSnapshot(ctx, routingTraceDeps{snapshot: source})
		if recorder.Code != http.StatusBadRequest || called {
			t.Errorf("%s status=%d sourceCalled=%v, want 400 without source", target, recorder.Code, called)
		}
	}
}

func TestRoutingSnapshotClampsUserAndLimit(t *testing.T) {
	for _, spec := range []struct {
		target string
		userID int
		limit  int
	}{
		{"", 0, 60},
		{"?user_id=7&limit=45", 7, 45},
		{"?limit=0", 0, 1},
		{"?limit=121", 0, 120},
		{"?user_id=0", 0, 60},
	} {
		ctx, recorder := newRoutingTestContext("/api/v1/routing/snapshot" + spec.target)
		var gotUser, gotLimit int
		source := func(userID int, limit int) relay.RoutingSnapshot {
			gotUser, gotLimit = userID, limit
			return relay.RoutingSnapshot{}
		}
		serveRoutingSnapshot(ctx, routingTraceDeps{snapshot: source})
		if recorder.Code != http.StatusOK || gotUser != spec.userID || gotLimit != spec.limit {
			t.Errorf("%s status=%d snapshot(%d, %d), want 200 (%d, %d)", spec.target, recorder.Code, gotUser, gotLimit, spec.userID, spec.limit)
		}
	}
}

func TestRoutingSnapshotColdSummaryCounts(t *testing.T) {
	deps := routingTraceDeps{snapshot: func(int, int) relay.RoutingSnapshot {
		return relay.RoutingSnapshot{Routes: []relay.RoutingTrace{
			{Status: "failed", Tries: []relay.RoutingTry{{ChannelID: 1}, {ChannelID: 1}, {ChannelID: 2, Status: "skipped"}}},
			{Status: "ok"},
		}}
	}}
	snap := loadRoutingSnapshot(context.Background(), deps, 0, routingSnapshotDefaultLimit)
	if snap.Summary.Total != 2 || snap.Summary.Rerouted != 0 || snap.Summary.Errors != 1 {
		t.Fatalf("summary=%+v, want total=2 rerouted=1 errors=1", snap.Summary)
	}
}

func TestRoutingStreamRejectsInvalidToken(t *testing.T) {
	for _, target := range []string{"/api/v1/routing/stream", "/api/v1/routing/stream?token=bad"} {
		stub := newRoutingTraceStub(true, false)
		ctx, recorder := newRoutingTestContext(target)
		serveRoutingStream(ctx, stub.deps())
		revoked, subscribes, _ := stub.state()
		if recorder.Code != http.StatusUnauthorized || !strings.Contains(recorder.Body.String(), "invalid stream token") {
			t.Errorf("%s status=%d body=%q, want 401 invalid stream token", target, recorder.Code, recorder.Body.String())
		}
		if len(revoked) != 0 || subscribes != 0 {
			t.Errorf("%s revoked=%v subscribes=%d before authenticating", target, revoked, subscribes)
		}
	}
}

func TestRoutingStreamRevokesTokenBeforeAdminRejection(t *testing.T) {
	stub := newRoutingTraceStub(false, true)
	ctx, recorder := newRoutingTestContext("/api/v1/routing/stream?token=user-token")
	serveRoutingStream(ctx, stub.deps())
	revoked, subscribes, _ := stub.state()
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status=%d, want 403", recorder.Code)
	}
	if len(revoked) != 1 || revoked[0] != "user-token" {
		t.Errorf("revoked=%v, want [user-token] before the admin check", revoked)
	}
	if subscribes != 0 {
		t.Error("non-admin token subscribed to the trace stream")
	}
}

func TestRoutingStreamSnapshotAndUserFilter(t *testing.T) {
	stub := newRoutingTraceStub(true, true)
	engine := gin.New()
	engine.GET("/api/v1/routing/stream", func(c *gin.Context) { serveRoutingStream(c, stub.deps()) })
	server := httptest.NewServer(engine)
	defer server.Close()
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Get(server.URL + "/api/v1/routing/stream?token=admin-token&user_id=7")
	if err != nil {
		t.Fatalf("open routing stream: %v", err)
	}
	defer response.Body.Close()
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		t.Errorf("content type=%q, want text/event-stream", contentType)
	}
	reader := bufio.NewReader(response.Body)
	if event, _ := readRoutingSSEFrame(t, reader); event != "snapshot" {
		t.Fatalf("first frame=%q, want snapshot", event)
	}
	revoked, _, snapshotArgs := stub.state()
	if len(snapshotArgs) != 1 || snapshotArgs[0] != [2]int{7, routingSnapshotDefaultLimit} {
		t.Errorf("snapshot args=%v, want [[7 60]]", snapshotArgs)
	}
	if len(revoked) != 1 || revoked[0] != "admin-token" {
		t.Errorf("revoked=%v, want [admin-token]", revoked)
	}
	stub.traces <- relay.RoutingTrace{UserID: 8}
	stub.traces <- relay.RoutingTrace{UserID: 7}
	event, data := readRoutingSSEFrame(t, reader)
	var trace relay.RoutingTrace
	if event != "route" || json.Unmarshal([]byte(data), &trace) != nil || trace.UserID != 7 {
		t.Fatalf("route frame event=%q data=%q, want matching user 7", event, data)
	}
	response.Body.Close()
	select {
	case <-stub.unsubscribed:
	case <-time.After(5 * time.Second):
		t.Fatal("routing stream did not unsubscribe after client disconnect")
	}
	if _, subscribes, _ := stub.state(); subscribes != 1 {
		t.Errorf("subscribe calls=%d, want 1", subscribes)
	}
}

func TestRoutingSnapshotHydratesColdStartWithoutBodyLeak(t *testing.T) {
	nowUnix := time.Now().UTC().Unix()
	deps := routingTraceDeps{
		snapshot: func(int, int) relay.RoutingSnapshot {
			return relay.RoutingSnapshot{GatewayLabel: "Moxia"}
		},
		listLogs: func(_ context.Context, userID int, limit int) ([]model.RelayLog, error) {
			if userID != 0 || limit != routingSnapshotColdThreshold {
				t.Errorf("listLogs(%d, %d), want (0, %d)", userID, limit, routingSnapshotColdThreshold)
			}
			return []model.RelayLog{
				{
					ID:                  191234567890123456,
					UserID:              5,
					UserName:            "alice",
					APIKeyID:            9,
					RequestAPIKeyName:   "prod-key",
					Time:                nowUnix,
					RequestEndpoint:     "/v1/messages",
					RequestUserAgent:    "claude-cli/2.1",
					RequestModelName:    "claude-sonnet-4-6",
					ChannelId:           22,
					ChannelName:         "backup-ch",
					ActualModelName:     "claude-sonnet-4-6",
					InputTokens:         1200,
					OutputTokens:        300,
					CacheHitTokens:      800,
					CacheInputTokens:    1200,
					Ftut:                420,
					UseTime:             1600,
					Cost:                0.012,
					RequestContent:      "SUPER_SECRET_USER_PROMPT",
					ResponseContent:     "SUPER_SECRET_ASSISTANT_REPLY",
					UpstreamRequestBody: "SUPER_SECRET_UPSTREAM_BODY",
					Attempts: []model.ChannelAttempt{
						{ChannelID: 21, ChannelName: "primary-ch", ModelName: "claude-sonnet-4-6", AttemptNum: 1, Status: model.AttemptFailed, Duration: 250, Msg: "upstream 429"},
						{ChannelID: 22, ChannelName: "backup-ch", ModelName: "claude-sonnet-4-6", AttemptNum: 2, Status: model.AttemptSuccess, Duration: 1350},
					},
				},
			}, nil
		},
	}

	snap := loadRoutingSnapshot(context.Background(), deps, 0, routingSnapshotDefaultLimit)
	if len(snap.Routes) != 1 || !snap.Routes[0].Hydrated || !snap.Routes[0].Done {
		t.Fatalf("unexpected hydrated routes: %+v", snap.Routes)
	}
	r := snap.Routes[0]
	if !r.Rerouted || r.PromptTokens != 1200 || r.Prompt == nil || r.Prompt.WindowModel != r.ServedModel {
		t.Fatalf("bad prompt or reroute %+v", r)
	}
	if r.ID >= (1<<53) || r.ClientLabel != "Claude Code" || len(r.Tries) != 2 || len(r.Candidates) != 2 {
		t.Fatalf("unexpected hydrated trace fields: %+v", r)
	}
	if snap.Summary.Total != 1 || snap.Summary.Rerouted != 1 || snap.Summary.Errors != 0 {
		t.Fatalf("summary=%+v, want total=1 rerouted=1 errors=0", snap.Summary)
	}
	if len(snap.UsersSeen) != 1 || snap.UsersSeen[0].UserID != 5 || snap.UsersSeen[0].UserName != "alice" {
		t.Fatalf("usersSeen=%+v, want alice(5)", snap.UsersSeen)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	for _, secret := range []string{"SUPER_SECRET_USER_PROMPT", "SUPER_SECRET_ASSISTANT_REPLY", "SUPER_SECRET_UPSTREAM_BODY"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("snapshot leaked %q", secret)
		}
	}
}
