package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func setupRaceTestRequest(t *testing.T, baseURL string) (*httptest.ResponseRecorder, *relayRequest, *dbmodel.Channel) {
	t.Helper()

	balancer.ResetRuntimeTelemetry()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ginContext, _ := gin.CreateTestContext(recorder)
	ginContext.Request = httptest.NewRequest(
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
	)
	ginContext.Request.Header.Set("Content-Type", "application/json")

	messageText := "hi"
	internalRequest := &transformerModel.InternalLLMRequest{
		Model: "gpt-4o",
		Messages: []transformerModel.Message{{
			Role:    "user",
			Content: transformerModel.MessageContent{Content: &messageText},
		}},
	}
	group := dbmodel.Group{Items: []dbmodel.GroupItem{{ChannelID: 1, ModelName: "gpt-4o"}}}
	iterator := balancer.NewIterator(group, 0, "gpt-4o")
	if !iterator.Next() {
		t.Fatal("expected race test iterator candidate")
	}

	request := &relayRequest{
		c:               ginContext,
		inboundType:     inbound.InboundTypeOpenAIChat,
		inAdapter:       inbound.Get(inbound.InboundTypeOpenAIChat),
		internalRequest: internalRequest,
		metrics:         NewRelayMetrics(0, 0, "127.0.0.1", "gpt-4o", internalRequest),
		requestModel:    "gpt-4o",
		iter:            iterator,
	}
	channel := &dbmodel.Channel{
		ID:                 1,
		Name:               "race-channel",
		Type:               outbound.OutboundTypeOpenAIChat,
		Enabled:            true,
		BaseUrls:           []dbmodel.BaseUrl{{URL: baseURL}},
		RaceMode:           true,
		RaceKeyConcurrency: 2,
	}
	balancer.ResetScoped(channel.ID, 0, request.requestModel)
	return recorder, request, channel
}

// singleChannelTestQueue uses the handler's contender builder with an explicit
// empty prompt snapshot. Ordering, eligibility and per-key templates are real.
func singleChannelTestQueue(req *relayRequest, channel *dbmodel.Channel, keys []dbmodel.ChannelKey) []raceContender {
	item := dbmodel.GroupItem{ChannelID: channel.ID, ModelName: req.internalRequest.Model}
	queue, _ := buildGroupRaceContenders(req.c.Request.Context(), req, item, channel, keys, routeGroupResult{}, "chat", nil)
	return queue
}

func TestRaceEligibilityAndConcurrencyClamp(t *testing.T) {
	recorder := httptest.NewRecorder()
	ginContext, _ := gin.CreateTestContext(recorder)
	ginContext.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	request := &relayRequest{c: ginContext, internalRequest: &transformerModel.InternalLLMRequest{Model: "gpt-4o"}}
	channel := &dbmodel.Channel{ID: 1455001, Enabled: true, RaceMode: true}
	keys := []dbmodel.ChannelKey{{ID: 1, ChannelID: channel.ID, Enabled: true}, {ID: 2, ChannelID: channel.ID, Enabled: true}}

	if len(singleChannelTestQueue(request, channel, keys)) != 2 {
		t.Fatal("expected eligible text request with two keys to race")
	}
	request.interventionKeyID = 1
	if len(singleChannelTestQueue(request, channel, keys)) != 0 {
		t.Fatal("manual intervention must force one selected key")
	}
	request.interventionKeyID = 0
	ginContext.Request.URL.Path = "/v1/videos"
	if len(singleChannelTestQueue(request, channel, keys)) != 0 {
		t.Fatal("video requests must not race")
	}
	if clampRaceConcurrency(1) != 2 || clampRaceConcurrency(3) != 3 || clampRaceConcurrency(9) != 5 {
		t.Fatal("race concurrency must clamp to 2..5")
	}
}

func TestPrepareRacerAttemptDoesNotMutateParentRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	_, request, channel := setupRaceTestRequest(t, server.URL)
	parentInternalRequest := request.internalRequest

	preparedAttempt, outboundRequest, _, err := prepareRacerAttempt(
		context.Background(),
		request,
		channel,
		dbmodel.ChannelKey{ID: 1, ChannelID: channel.ID, Enabled: true, ChannelKey: "key-one"},
		outbound.Get(outbound.OutboundTypeOpenAIChat),
	)
	if err != nil {
		t.Fatalf("prepare racer: %v", err)
	}
	if preparedAttempt.internalRequest == parentInternalRequest {
		t.Fatal("racer must own an isolated internal request")
	}
	if request.internalRequest != parentInternalRequest {
		t.Fatal("preparing a racer mutated the parent request pointer")
	}
	if got := outboundRequest.Header.Get("Authorization"); got != "Bearer key-one" {
		t.Fatalf("authorization = %q, want racer key", got)
	}
}

func TestChannelRaceFast200WinsAfter429(t *testing.T) {
	// Only an upstream arrival proves that the loser was actually dispatched.
	// The deadline fails a broken fixture; it never releases the winning response.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	slowArrived, rateLimitedReplied := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		switch request.Header.Get("Authorization") {
		case "Bearer rate-limited":
			responseWriter.Header().Set("Content-Type", "application/json")
			responseWriter.WriteHeader(http.StatusTooManyRequests)
			_, _ = responseWriter.Write([]byte(`{"error":{"message":"busy"}}`))
			if err := http.NewResponseController(responseWriter).Flush(); err != nil {
				t.Errorf("flush upstream 429: %v", err)
				return
			}
			close(rateLimitedReplied)
		case "Bearer healthy":
			for _, ready := range []<-chan struct{}{rateLimitedReplied, slowArrived} {
				select {
				case <-ready:
				case <-ctx.Done():
					return
				}
			}
			responseWriter.Header().Set("Content-Type", "application/json")
			_, _ = responseWriter.Write([]byte(`{"id":"race-win","choices":[{"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}]}`))
		case "Bearer slow":
			close(slowArrived)
			select {
			case <-request.Context().Done():
			case <-ctx.Done():
			}
		default:
			responseWriter.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer server.Close()
	defer cancel()

	recorder, request, channel := setupRaceTestRequest(t, server.URL)
	request.c.Request = request.c.Request.WithContext(ctx)
	channel.RaceKeyConcurrency = 3
	keys := []dbmodel.ChannelKey{
		{ID: 1, ChannelID: channel.ID, Enabled: true, ChannelKey: "rate-limited"},
		{ID: 2, ChannelID: channel.ID, Enabled: true, ChannelKey: "healthy", Remark: "winner"},
		{ID: 3, ChannelID: channel.ID, Enabled: true, ChannelKey: "slow"},
	}

	queue := singleChannelTestQueue(request, channel, keys)
	wave, remainingKeys := nextRaceWave(queue, request.metrics)
	if len(wave) != 3 {
		t.Fatalf("first wave size = %d, want all three keys", len(wave))
	}
	result, winner := runGroupRace(request, queue, "chat", 0)
	if err := ctx.Err(); err != nil {
		t.Fatalf("race fixture hit its deadline: %v", err)
	}
	if !result.Success {
		t.Fatalf("race failed: %v", result.Err)
	}
	if len(remainingKeys) != 0 {
		t.Fatalf("remaining keys = %d, want 0", len(remainingKeys))
	}
	if !strings.Contains(recorder.Body.String(), "recovered") {
		t.Fatalf("winner response missing: %s", recorder.Body.String())
	}
	if winner == nil || winner.key.ID != 2 {
		t.Fatalf("winner = %#v, want key 2", winner)
	}
	if request.metrics.ChannelKeyRemark != "winner" {
		t.Fatalf("winner key remark = %q", request.metrics.ChannelKeyRemark)
	}
	loserWasRecordedAsRacedOut := false
	for _, attempt := range request.iter.Attempts() {
		if attempt.ChannelKeyID == 3 && attempt.Msg == "raced_out" {
			loserWasRecordedAsRacedOut = true
			break
		}
	}
	if !loserWasRecordedAsRacedOut {
		t.Fatalf("slow loser was not recorded as raced_out: %#v", request.iter.Attempts())
	}
}

func TestChannelRaceHedgeSkipsSecondKeyAfterFastWinner(t *testing.T) {
	var secondKeyHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") == "Bearer second" {
			secondKeyHits.Add(1)
		}
		responseWriter.Header().Set("Content-Type", "application/json")
		_, _ = responseWriter.Write([]byte(`{"id":"hedge-win","choices":[{"message":{"role":"assistant","content":"fast"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	_, request, channel := setupRaceTestRequest(t, server.URL)
	channel.RaceDelayMs = 200
	keys := []dbmodel.ChannelKey{
		{ID: 1, ChannelID: channel.ID, Enabled: true, ChannelKey: "first"},
		{ID: 2, ChannelID: channel.ID, Enabled: true, ChannelKey: "second"},
	}
	result, _ := runGroupRace(request, singleChannelTestQueue(request, channel, keys), "chat", 0)
	if !result.Success {
		t.Fatalf("hedged race failed: %v", result.Err)
	}
	if secondKeyHits.Load() != 0 {
		t.Fatalf("delayed hedge launched after winner: hits=%d", secondKeyHits.Load())
	}
	for _, attempt := range request.iter.Attempts() {
		if attempt.ChannelKeyID == 2 {
			t.Fatalf("undispatched hedge appeared in attempts: %#v", attempt)
		}
	}
}

// The parent snapshot must be a true value snapshot: later mutations of the parent (the
// winner handoff writes parentReq.internalRequest / metrics.PromptSnapshot) must never
// reach a racer's copy, while the total clock stays the one shared object.
func TestCopyRelayRequestForRacerSnapshotIsIndependent(t *testing.T) {
	parent := &relayRequest{
		apiKeyID:      11,
		requestModel:  "gpt-4o",
		stickyEnabled: true,
		totalClock:    &relayTotalClock{},
		metrics: &RelayMetrics{
			APIKeyID:       11,
			PromptSnapshot: promptOverrideSnapshot{Mode: dbmodel.PromptOverrideModeAppendSystem},
		},
	}
	parent.precontentHeartbeatCommitted.Store(true)

	snapshot := copyRelayRequestForRacer(parent, &transformerModel.InternalLLMRequest{Model: "gpt-4o"})
	if snapshot == nil {
		t.Fatal("snapshot is nil")
	}

	// Scalars: a later parent write must not leak into the snapshot.
	parent.apiKeyID = 99
	parent.requestModel = "changed"
	if snapshot.apiKeyID != 11 || snapshot.requestModel != "gpt-4o" {
		t.Fatalf("snapshot scalars tracked the parent: apiKeyID=%d model=%q", snapshot.apiKeyID, snapshot.requestModel)
	}

	// Atomic flag: copied by value at snapshot time, not shared.
	if !snapshot.precontentHeartbeatCommitted.Load() {
		t.Fatal("atomic heartbeat-commit flag must be copied at snapshot time")
	}
	parent.precontentHeartbeatCommitted.Store(false)
	if !snapshot.precontentHeartbeatCommitted.Load() {
		t.Fatal("snapshot atomic flag must not follow later parent stores")
	}

	// Metrics: an independent value copy, so a parent PromptSnapshot write cannot race it.
	if snapshot.metrics == parent.metrics {
		t.Fatal("snapshot must own its own metrics value")
	}
	if snapshot.metrics.PromptSnapshot.Mode != dbmodel.PromptOverrideModeAppendSystem {
		t.Fatalf("snapshot lost the copied prompt snapshot: %#v", snapshot.metrics.PromptSnapshot)
	}
	parent.metrics.PromptSnapshot = promptOverrideSnapshot{Mode: dbmodel.PromptOverrideModeReplaceSystem}
	if snapshot.metrics.PromptSnapshot.Mode != dbmodel.PromptOverrideModeAppendSystem {
		t.Fatal("a later parent metrics write must not touch the snapshot")
	}

	// The total clock is SHARED by design: one ceiling across every racer.
	if snapshot.totalClock != parent.totalClock {
		t.Fatal("totalClock must remain the shared ceiling object")
	}

	// The snapshot must also carry the contender's own internal request.
	if snapshot.internalRequest == nil || snapshot.internalRequest.Model != "gpt-4o" {
		t.Fatalf("snapshot internal request not carried: %#v", snapshot.internalRequest)
	}
}

func TestGroupRaceEmptyBodyLosesToRealChannel(t *testing.T) {
	emptyWire, realWire := make(chan string, 1), make(chan string, 1)
	emptyArrived := make(chan struct{})
	emptyServer := httptest.NewServer(http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		body := checkOutboundBearer(t, request, "race-empty-key")
		select {
		case emptyWire <- string(body):
			close(emptyArrived)
		default:
			t.Error("empty contender sent more than once")
		}
		responseWriter.Header().Set("Content-Type", "application/json")
		_, _ = responseWriter.Write([]byte(`{}`))
	}))
	defer emptyServer.Close()
	realServer := httptest.NewServer(http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		body := checkOutboundBearer(t, request, "race-real-key")
		select {
		case realWire <- string(body):
		default:
			t.Error("real contender sent more than once")
		}
		// Wait for both requests to reach the fake upstream before replying to the winner.
		select {
		case <-emptyArrived:
		case <-request.Context().Done():
			return
		case <-time.After(5 * time.Second):
			t.Error("empty contender did not arrive before winner response")
			responseWriter.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		time.Sleep(120 * time.Millisecond)
		responseWriter.Header().Set("Content-Type", "application/json")
		_, _ = responseWriter.Write([]byte(`{"id":"win","choices":[{"message":{"role":"assistant","content":"real answer"},"finish_reason":"stop"}]}`))
	}))
	defer realServer.Close()

	_, request, _ := setupRaceTestRequest(t, emptyServer.URL)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	enableOutboundBodyLogForTest(t)
	original := request.internalRequest
	emptyChannel := &dbmodel.Channel{ID: 1, Name: "empty", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, RaceMode: true, BaseUrls: []dbmodel.BaseUrl{{URL: emptyServer.URL}}}
	realChannel := &dbmodel.Channel{ID: 2, Name: "real", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, RaceMode: true, BaseUrls: []dbmodel.BaseUrl{{URL: realServer.URL}}}
	emptyChannel.ModelMapping = map[string]string{"gpt-4o": "empty-model"}
	realChannel.ModelMapping = map[string]string{"gpt-4o": "winner-model"}
	override := `{"user":"winner-wire"}`
	realChannel.ParamOverride = &override

	contenders := []raceContender{
		{channel: emptyChannel, key: dbmodel.ChannelKey{ID: 1, ChannelID: 1, Enabled: true, ChannelKey: "race-empty-key"}, internalRequest: original, runtimeModel: "gpt-4o"},
		{channel: realChannel, key: dbmodel.ChannelKey{ID: 2, ChannelID: 2, Enabled: true, ChannelKey: "race-real-key"}, internalRequest: original, runtimeModel: "gpt-4o"},
	}
	result, winner := runRaceContenders(request, contenders, "chat", 30)
	if !result.Success {
		t.Fatalf("race failed: %v", result.Err)
	}
	if winner == nil || winner.channel.ID != 2 {
		t.Fatalf("winner = %#v, want the real channel", winner)
	}
	readWire := func(wire <-chan string) string {
		t.Helper()
		select {
		case body := <-wire:
			return body
		default:
			t.Fatal("contender did not reach the fake upstream")
			return ""
		}
	}
	loserBody, winnerBody := readWire(emptyWire), readWire(realWire)
	if !strings.Contains(loserBody, `"model":"empty-model"`) || strings.Contains(loserBody, "winner-wire") || strings.Contains(loserBody, "race-real-key") {
		t.Fatalf("loser received the wrong body: %s", loserBody)
	}
	if !strings.Contains(winnerBody, `"model":"winner-model"`) || !strings.Contains(winnerBody, `"user":"winner-wire"`) || strings.Contains(winnerBody, "race-empty-key") {
		t.Fatalf("winner received the wrong body: %s", winnerBody)
	}
	if original.Model != "gpt-4o" || request.internalRequest == original || request.metrics.upstreamRequestBody != winnerBody {
		t.Fatalf("race changed the input or published the wrong wire snapshot: %q", request.metrics.upstreamRequestBody)
	}
	sawWinner := false
	for _, attempt := range request.iter.Attempts() {
		if attempt.ChannelID == 1 && attempt.Msg == "raced_out" {
			t.Fatalf("a probed-but-empty 200 must not be recorded as raced_out: %#v", request.iter.Attempts())
		}
		if attempt.ChannelID == realChannel.ID && attempt.ChannelKeyID == 2 && attempt.Status == dbmodel.AttemptSuccess && attempt.UpstreamPath == "/v1/chat/completions" {
			sawWinner = true
		}
	}
	if !sawWinner {
		t.Fatalf("winning key/path missing from audit: %+v", request.iter.Attempts())
	}
}

func TestRaceRealSendFailureIsNotRacedOut(t *testing.T) {
	// Port 1 is never listening: this forces a real transport error, not a race cancel.
	_, request, channel := setupRaceTestRequest(t, "http://127.0.0.1:1")
	contenders := []raceContender{
		{channel: channel, key: dbmodel.ChannelKey{ID: 1, ChannelID: channel.ID, Enabled: true, ChannelKey: "k1"}, internalRequest: request.internalRequest, runtimeModel: "gpt-4o"},
	}
	result, winner := runRaceContenders(request, contenders, "chat", 30)
	if result.Success || winner != nil {
		t.Fatalf("unreachable upstream must fail: result=%#v winner=%#v", result, winner)
	}
	if result.Err == nil {
		t.Fatal("expected a real failure error")
	}
	sawRealFailure := false
	for _, attempt := range request.iter.Attempts() {
		if attempt.Msg == "raced_out" {
			t.Fatalf("a real send failure must not be raced_out: %#v", request.iter.Attempts())
		}
		if attempt.Status == dbmodel.AttemptFailed {
			sawRealFailure = true
		}
	}
	if !sawRealFailure {
		t.Fatalf("expected a real (non raced_out) failure attempt: %#v", request.iter.Attempts())
	}
}

func TestGroupRaceAllFailedPropagatesRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		responseWriter.Header().Set("Retry-After", "7")
		responseWriter.Header().Set("Content-Type", "application/json")
		responseWriter.WriteHeader(http.StatusTooManyRequests)
		_, _ = responseWriter.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer server.Close()

	_, request, _ := setupRaceTestRequest(t, server.URL)
	ch1 := &dbmodel.Channel{ID: 1, Name: "a", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, RaceMode: true, BaseUrls: []dbmodel.BaseUrl{{URL: server.URL}}}
	ch2 := &dbmodel.Channel{ID: 2, Name: "b", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, RaceMode: true, BaseUrls: []dbmodel.BaseUrl{{URL: server.URL}}}
	contenders := []raceContender{
		{channel: ch1, key: dbmodel.ChannelKey{ID: 1, ChannelID: 1, Enabled: true, ChannelKey: "k1"}, internalRequest: request.internalRequest, runtimeModel: "gpt-4o"},
		{channel: ch2, key: dbmodel.ChannelKey{ID: 2, ChannelID: 2, Enabled: true, ChannelKey: "k2"}, internalRequest: request.internalRequest, runtimeModel: "gpt-4o"},
	}
	result, _ := runGroupRace(request, contenders, "chat", 30)
	if result.Success {
		t.Fatal("all-429 race must not succeed")
	}
	if result.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", result.StatusCode)
	}
	if result.RetryAfter != 7*time.Second {
		t.Fatalf("retry-after = %v, want 7s", result.RetryAfter)
	}
}

func TestPerRacerOutboundAdapterIsolation(t *testing.T) {
	_, request, channel := setupRaceTestRequest(t, "http://127.0.0.1:1")
	// Probe the Anthropic outbound instead of the OpenAI chat one: the chat adapter is a
	// zero-size struct, so two fresh instances MAY legally share one address and the
	// pointer-identity assertions below would be vacuous. This adapter carries per-racer stream
	// state, so distinctness is a real property.
	channel.Type = outbound.OutboundTypeAnthropic

	first := outbound.Get(outbound.OutboundTypeAnthropic)
	second := outbound.Get(outbound.OutboundTypeAnthropic)
	if first == nil || second == nil {
		t.Fatal("outbound.Get must return an adapter")
	}
	if first == second {
		t.Fatal("outbound.Get must return a fresh adapter instance per racer")
	}

	ra1, _, _, err := prepareRacerAttemptForTemplate(context.Background(), request, channel,
		dbmodel.ChannelKey{ID: 1, ChannelID: channel.ID, Enabled: true, ChannelKey: "k1"}, request.internalRequest, first, false)
	if err != nil {
		t.Fatalf("prepare racer 1: %v", err)
	}
	defer ra1.redactClose()
	ra2, _, _, err := prepareRacerAttemptForTemplate(context.Background(), request, channel,
		dbmodel.ChannelKey{ID: 2, ChannelID: channel.ID, Enabled: true, ChannelKey: "k2"}, request.internalRequest, second, false)
	if err != nil {
		t.Fatalf("prepare racer 2: %v", err)
	}
	defer ra2.redactClose()

	if ra1.outAdapter != first || ra2.outAdapter != second {
		t.Fatal("each racer must keep the adapter instance it was given")
	}
	if ra1.outAdapter == ra2.outAdapter {
		t.Fatal("racers must not share one outbound adapter instance")
	}
}

func TestChannelRaceAllFailedReturnsRemainingKeys(t *testing.T) {
	var hits [3]atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		switch request.Header.Get("Authorization") {
		case "Bearer one":
			hits[0].Add(1)
		case "Bearer two":
			hits[1].Add(1)
		case "Bearer three":
			if hits[0].Load() != 1 || hits[1].Load() != 1 {
				t.Error("tail key arrived before the first wave finished")
			}
			hits[2].Add(1)
		default:
			t.Error("unexpected key")
		}
		responseWriter.WriteHeader(http.StatusTooManyRequests)
		_, _ = responseWriter.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer server.Close()

	_, request, channel := setupRaceTestRequest(t, server.URL)
	keys := []dbmodel.ChannelKey{
		{ID: 1, ChannelID: channel.ID, Enabled: true, ChannelKey: "one"},
		{ID: 2, ChannelID: channel.ID, Enabled: true, ChannelKey: "two"},
		{ID: 3, ChannelID: channel.ID, Enabled: true, ChannelKey: "three"},
	}
	queue := singleChannelTestQueue(request, channel, keys)
	wave, remainingKeys := nextRaceWave(queue, request.metrics)
	if len(wave) != 2 || len(remainingKeys) != 1 || remainingKeys[0].key.ID != 3 {
		t.Fatalf("wave size = %d, remainder = %#v, want 2 then key 3", len(wave), remainingKeys)
	}
	result, winner := runGroupRace(request, queue, "chat", 0)
	if result.Success || result.Written || winner != nil || result.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("result = %#v, want 429 failure", result)
	}
	for i := range hits {
		if got := hits[i].Load(); got != 1 {
			t.Fatalf("key %d dispatched %d times, want exactly once", i+1, got)
		}
	}
}
