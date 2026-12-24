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
		consume: func(token string) (routingStreamTicket, bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if token == "" || !s.valid {
				return routingStreamTicket{}, false
			}
			s.valid = false
			s.revoked = append(s.revoked, token)
			return routingStreamTicket{actorUserID: 13, issuedAdmin: s.isAdmin}, true
		},
		viewerState: func(context.Context, int) (bool, bool, error) { return true, true, nil },
		heartbeat:   time.Second,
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
		listLogs: func(_ context.Context, scope model.RelayLogScope, limit int) ([]model.RelayLog, error) {
			userID := scope.UserID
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

func TestRoutingStreamRejectsRevocationDuringSnapshot(t *testing.T) {
	stub := newRoutingTraceStub(true, true)
	deps := stub.deps()
	checks := 0
	deps.viewerState = func(ctx context.Context, actor int) (bool, bool, error) {
		checks++
		deadline, bounded := ctx.Deadline()
		if actor != 13 || !bounded || time.Until(deadline) > streamQueryTimeout {
			t.Fatal("role lookup must have a deadline and use the immutable actor")
		}
		return checks == 1, true, nil
	}
	deps.listLogs = func(ctx context.Context, scope model.RelayLogScope, _ int) ([]model.RelayLog, error) {
		if _, ok := ctx.Deadline(); !ok || scope.UserID != 7 {
			t.Fatal("hydration lost its deadline or target filter")
		}
		return []model.RelayLog{{ID: 11, UserID: 7, ChannelName: "fixture-private-route"}}, nil
	}
	c, rec := newRoutingTestContext("/api/v1/routing/stream?token=issued&user_id=7")
	serveRoutingStream(c, deps)
	if checks != 2 || strings.Contains(rec.Body.String(), "snapshot") || strings.Contains(rec.Body.String(), "fixture-private-route") {
		t.Fatal("snapshot candidate crossed a revoked role boundary")
	}
}

func TestRoutingStreamRechecksIdleAndDelta(t *testing.T) {
	for _, name := range []string{"heartbeat", "delta"} {
		t.Run(name, func(t *testing.T) {
			stub := newRoutingTraceStub(true, true)
			deps := stub.deps()
			deps.heartbeat = 5 * time.Millisecond
			if name == "delta" {
				deps.heartbeat = time.Hour
				stub.traces <- relay.RoutingTrace{UserID: 7, UserName: "fixture-revoked-row"}
			}
			checks := 0
			deps.viewerState = func(ctx context.Context, actor int) (bool, bool, error) {
				checks++
				return checks <= 2, name == "delta" || checks <= 2, nil
			}
			rec := newCountingRecorder()
			c, _ := gin.CreateTestContext(rec)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/routing/stream?token=issued", nil).WithContext(ctx)
			serveRoutingStream(c, deps)
			body := rec.text()
			if checks != 3 || ctx.Err() != nil || !strings.Contains(body, "event: snapshot") ||
				strings.Contains(body, "event: route") || strings.Contains(body, ": heartbeat") {
				t.Fatalf("stream must stop at first failed %s authorization: checks=%d", name, checks)
			}
			select {
			case <-stub.unsubscribed:
			default:
				t.Fatal("revocation did not release the subscription")
			}
		})
	}
}

func TestRoutingTicketScopeAppliesToSnapshotAggregatesHydrationAndDelta(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)
	token := mintStreamTicket(t, admin, "api_key_id=17&endpoint=messages&model=fixture")
	stub := newRoutingTraceStub(true, true)
	deps := stub.deps()
	deps.consume = consumeRoutingStreamTicket
	deps.snapshot = func(userID, limit int) relay.RoutingSnapshot {
		if limit != 0 {
			t.Fatal("pre-filter top-N drops matching traces behind other keys")
		}
		return relay.RoutingSnapshot{
			Summary:   relay.RoutingSummary{Total: 66},
			UsersSeen: []relay.RoutingUserSeen{{UserID: 9, UserName: "excluded-chooser", RequestCount: 66}},
			Routes: []relay.RoutingTrace{
				{ID: 5, APIKeyID: 17, UserID: 3, UserName: "included-live", Model: "fixture", Endpoint: "messages"},
				{ID: 4, APIKeyID: 25, UserID: 9, UserName: "excluded-key", Model: "fixture", Endpoint: "messages"},
				{ID: 3, APIKeyID: 17, UserID: 9, UserName: "excluded-model", Model: "other", Endpoint: "messages"},
			},
		}
	}
	deps.listLogs = func(ctx context.Context, f model.RelayLogScope, _ int) ([]model.RelayLog, error) {
		if f.APIKeyID != 17 || f.Model != "fixture" || f.Endpoint != "messages" {
			t.Fatal("hydration lost the signed predicates")
		}
		return []model.RelayLog{
			{ID: 1, Time: 500, APIKeyID: 17, UserID: 3, UserName: "included-cold", RequestModelName: "fixture", RequestEndpoint: "messages"},
			{ID: 2, Time: 500, APIKeyID: 25, UserID: 9, UserName: "excluded-cold", RequestModelName: "fixture", RequestEndpoint: "messages"},
		}, nil
	}
	stub.traces <- relay.RoutingTrace{APIKeyID: 25, UserID: 3, UserName: "excluded-delta", Model: "fixture", Endpoint: "messages"}
	stub.traces <- relay.RoutingTrace{APIKeyID: 17, UserID: 3, UserName: "included-delta", Model: "fixture", Endpoint: "messages"}
	close(stub.traces)
	rec := newCountingRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/routing/stream?token="+token, nil)
	serveRoutingStream(c, deps)
	body := rec.text()
	for _, marker := range []string{"included-live", "included-cold", "included-delta", "\"total\":2", "\"request_count\":2"} {
		if !strings.Contains(body, marker) {
			t.Errorf("scoped stream lost %s", marker)
		}
	}
	if strings.Contains(body, "excluded-") || strings.Contains(body, "\"total\":66") {
		t.Fatal("out-of-scope metadata contributed to a frame or aggregate")
	}
}

func TestHistoricalFiltersCannotBeRedeemedOnOtherStreams(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)
	for _, restricted := range []string{"severity=warn", "search=fixture", "request_source=mcp", "retried=true", "upstream_model_mismatch=false", "start_time=1&end_time=2"} {
		for _, alternate := range []gin.HandlerFunc{streamRoutingSSE, LogStreamSSE} {
			token := mintStreamTicket(t, admin, restricted)
			c, rec := newRoutingTestContext("/stream?token=" + token)
			alternate(c)
			if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "data:") {
				t.Fatalf("%s cannot be widened by switching stream", restricted)
			}
			c, rec = newRoutingTestContext("/stream?token=" + token)
			streamLog(c)
			if rec.Code != http.StatusUnauthorized {
				t.Fatal("unsupported ticket was not consumed")
			}
		}
	}
}
