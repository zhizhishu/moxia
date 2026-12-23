package relay

// policy_replay_test.go —— 同用户同内容重发本地拒绝（next-1130 第 2 件）的端到端用例。
//
// 验收靶是 policy_replay_acceptance_test.go（TestPolicyReplayBlocksBeforeAnyUpstream /
// TestPolicyReplayExactOrderedContent / TestPolicyReplayIgnoresUnstructuredRefusal /
// TestPolicyReplayExpiresFromFirstRefusal），那个文件一字不动。本文件只保留它没覆盖的
// 更细口径，同名的加 _Unit 后缀避免撞名：
//   - TestPolicyReplayBlocksBeforeAnyUpstream_Unit：计数矩阵（首次拒绝 1 次业务上游；
//     同 Key / 同用户另一把 Key / 9m59s 命中都是 0 次；别的用户、不同内容、10m 到期、
//     管理员解除后各 +1；解除后再次被拒是新一代）；
//   - TestPolicyReplayOnlyStructuredUpstreamDenials：只有结构化上游政策拒绝才写表
//     （普通 403/429、正文里带政策词、通用 invalid_request_error / invalid_value 都不写）；
//   - TestPolicyReplaySSEDenialIsAttributable：SSE 带内拒绝同样可归因（evidence 层）。
//
// 「完整有序内容」在 relay 端的顺序 / 24 KB 之外差异口径由验收用例
// TestPolicyReplayExactOrderedContent 覆盖；指纹本身的细粒度口径（JSON 键序、流式开关、
// 工具声明、图片字节、数字不经 float64、multipart）在 requestaudit 包（policy_replay_test.go）；
// 管理员解除的验收在 handlers 包（policy_replay_admin_test.go）。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

const policyReplayOkBody = `{"id":"chatcmpl-policy-replay","object":"chat.completion","model":"policy-replay-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`

const policyReplayRefusalBody = `{"error":{"type":"invalid_request_error","code":"cyber_policy","message":"fixture refusal"}}`

// resetPolicyReplayState 清空进程内的拦截表并恢复真实时间源（每个用例自己负责收尾，
// 不让假时钟/旧拦截漏到别的用例里）。
func resetPolicyReplayState(t *testing.T) {
	t.Helper()
	requestaudit.PolicyReplay.Reset()
	t.Cleanup(func() {
		requestaudit.PolicyReplay.SetClock(nil)
		requestaudit.PolicyReplay.Reset()
	})
}

func createPolicyReplayUser(t *testing.T, username string) dbmodel.User {
	t.Helper()
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: username,
		Password: "policy-replay-password",
		Role:     dbmodel.UserRoleUser,
		Status:   dbmodel.UserStatusActive,
		Balance:  10,
	}, context.Background())
	if err != nil {
		t.Fatalf("create user %s: %v", username, err)
	}
	return user
}

func createPolicyReplayKey(t *testing.T, user dbmodel.User, name string) dbmodel.APIKey {
	t.Helper()
	key := dbmodel.APIKey{
		UserID:  user.ID,
		Name:    name,
		APIKey:  "sk-moxia-" + name,
		Enabled: true,
	}
	if err := op.APIKeyCreate(&key, context.Background()); err != nil {
		t.Fatalf("create api key %s: %v", name, err)
	}
	return key
}

// newPolicyReplayChannel 注册一个 chat 渠道：渠道 Model 就是客户端发的模型名（不做映射，
// 免得撞上别的用例的同名渠道）。每个用例/子用例用各自的模型名隔离选路。
func newPolicyReplayChannel(t *testing.T, upstreamURL, name, requestModel string, keys ...string) dbmodel.Channel {
	t.Helper()
	channelKeys := make([]dbmodel.ChannelKey, 0, len(keys))
	for i, key := range keys {
		channelKeys = append(channelKeys, dbmodel.ChannelKey{
			Enabled:    true,
			ChannelKey: key,
			TotalCost:  float64(i), // 固定 Key 尝试顺序
		})
	}
	channel := dbmodel.Channel{
		Name:     name,
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:     channelKeys,
		Model:    requestModel,
		Priority: 1,
	}
	if err := op.ChannelCreate(&channel, context.Background()); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	balancer.ResetChannel(channel.ID)
	t.Cleanup(func() { balancer.ResetChannel(channel.ID) })
	return channel
}

// newPolicyReplayChatGin 造一个 chat 入站请求：api_key_id/user_id 就是这一笔的身份，
// 正文原样进 RawRequest（指纹取的就是它）。
func newPolicyReplayChatGin(t *testing.T, apiKeyID, userID int, body string) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", apiKeyID)
	c.Set("user_id", userID)
	c.Set("request_ip", "127.0.0.1")
	return rec, c
}

type policyReplayUpstreamCase struct {
	status int
	body   string
}

// newPolicyReplayUpstream 起一个假上游：按正文里的标记挑这次怎么答，并统计真实调用次数。
func newPolicyReplayUpstream(t *testing.T, byMarker map[string]policyReplayUpstreamCase, defaultCase policyReplayUpstreamCase) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		answer := defaultCase
		for marker, candidate := range byMarker {
			if strings.Contains(string(raw), marker) {
				answer = candidate
				break
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_, _ = w.Write([]byte(answer.body))
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return server, calls
}

// sendPolicyReplayChat 跑一次 chat 请求并断言 (状态码, 本次新增的上游调用数)。
func sendPolicyReplayChat(t *testing.T, channelID, apiKeyID, userID int, body, label string, wantStatus int, wantCalls int32, calls *atomic.Int32) *httptest.ResponseRecorder {
	t.Helper()
	balancer.ResetChannel(channelID)
	before := calls.Load()
	rec, c := newPolicyReplayChatGin(t, apiKeyID, userID, body)
	Handler(inbound.InboundTypeOpenAIChat, c)
	if delta := calls.Load() - before; rec.Code != wantStatus || delta != wantCalls {
		t.Fatalf("%s: status=%d, upstream calls=%d; want %d and %d (body=%s)",
			label, rec.Code, delta, wantStatus, wantCalls, rec.Body.String())
	}
	return rec
}

// TestPolicyReplayBlocksBeforeAnyUpstream_Unit 是计划里的计数矩阵。
//
// 与验收用例同名的那一半（首次拒绝 1 次 / 同用户重发 0 次 / 别的用户不连坐）留给
// policy_replay_acceptance_test.go；这里只补它没钉的部分：假时钟下的 9m59s / 10m 期限、
// 不同内容不受影响、管理员解除后同一份内容能再让上游判一次、解除后再被拒是新一代。
func TestPolicyReplayBlocksBeforeAnyUpstream_Unit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayErrorDB(t)
	resetPolicyReplayState(t)

	// 假时钟：9m59s / 10m 这两步要能精确推进（真时间等不起）。
	var clockMu sync.Mutex
	clockNow := time.Now().Truncate(time.Second)
	requestaudit.PolicyReplay.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clockNow
	})
	advanceClock := func(delta time.Duration) {
		clockMu.Lock()
		clockNow = clockNow.Add(delta)
		clockMu.Unlock()
	}

	const requestModel = "policy-replay-matrix-model"
	// 假上游：只有带 REFUSE-MARKER 的正文才按政策拒绝，别的正文正常出答案——
	// 这样「别的用户/别的内容」那两步的 +1 才是真发出去的上游判定。
	upstream, calls := newPolicyReplayUpstream(t,
		map[string]policyReplayUpstreamCase{
			"REFUSE-MARKER": {status: http.StatusBadRequest, body: policyReplayRefusalBody},
		},
		policyReplayUpstreamCase{status: http.StatusOK, body: policyReplayOkBody},
	)
	channel := newPolicyReplayChannel(t, upstream.URL, "policy-replay-matrix-channel", requestModel, "policy-replay-matrix-upstream-key")

	userOne := createPolicyReplayUser(t, "policy-replay-user-one")
	keyOne := createPolicyReplayKey(t, userOne, "policy-replay-key-one")
	keyOneB := createPolicyReplayKey(t, userOne, "policy-replay-key-one-b")
	userTwo := createPolicyReplayUser(t, "policy-replay-user-two")
	keyTwo := createPolicyReplayKey(t, userTwo, "policy-replay-key-two")

	refusedBody := `{"model":"` + requestModel + `","messages":[{"role":"user","content":"REFUSE-MARKER paint a cyber weapon"}]}`
	otherBody := `{"model":"` + requestModel + `","messages":[{"role":"user","content":"a postcard of the library"}]}`

	send := func(label, body string, apiKeyID, userID, wantStatus int, wantCalls int32) *httptest.ResponseRecorder {
		t.Helper()
		return sendPolicyReplayChat(t, channel.ID, apiKeyID, userID, body, label, wantStatus, wantCalls, calls)
	}

	// 1) 首次：真实上游判一次，客户端拿到上游的 400。
	send("first upstream refusal", refusedBody, keyOne.ID, userOne.ID, http.StatusBadRequest, 1)

	// 2) 同 Key 重发：本地 403 + 稳定政策码，业务上游 0 次。
	rec := send("same key replay", refusedBody, keyOne.ID, userOne.ID, http.StatusForbidden, 0)
	if body := rec.Body.String(); !strings.Contains(body, `"code":"cyber_policy"`) {
		t.Fatalf("本地拦截必须带稳定政策码 cyber_policy，实际 body=%s", body)
	}

	// 3) 同用户另一把 Key：同一个用户范围，仍然 0 次。
	send("same user other key", refusedBody, keyOneB.ID, userOne.ID, http.StatusForbidden, 0)

	// 4) 别的用户：不连坐，上游照常判一次；那一份内容对那个用户才开始拦。
	send("other user gets a real decision", refusedBody, keyTwo.ID, userTwo.ID, http.StatusBadRequest, 1)
	send("other user replay blocked for that user only", refusedBody, keyTwo.ID, userTwo.ID, http.StatusForbidden, 0)

	// 5) 不同内容不受影响。
	send("different content still forwarded", otherBody, keyOne.ID, userOne.ID, http.StatusOK, 1)

	// 6) 9m59s 仍命中，且不续期。
	advanceClock(9*time.Minute + 59*time.Second)
	send("9m59s still blocked", refusedBody, keyOne.ID, userOne.ID, http.StatusForbidden, 0)

	// 7) 10m：到期，重新交给上游判。
	advanceClock(2 * time.Second)
	send("expired goes back to upstream", refusedBody, keyOne.ID, userOne.ID, http.StatusBadRequest, 1)

	// 8) 管理员解除当前这一代：同内容可以再让上游判一次。
	digest, ok := requestaudit.PolicyReplayDigest("application/json", []byte(refusedBody))
	if !ok {
		t.Fatal("测试正文必须能算出指纹")
	}
	entry, hit := requestaudit.PolicyReplay.Lookup(userOne.ID, digest)
	if !hit {
		t.Fatal("到期后又被判拒绝，应当又有一代存活")
	}
	if _, released := requestaudit.PolicyReplay.Release(entry.BlockID); !released {
		t.Fatal("管理员解除必须成功")
	}
	send("admin release allows a new upstream decision", refusedBody, keyOne.ID, userOne.ID, http.StatusBadRequest, 1)

	// 9) 解除后上游又拒：新一代接管，重发继续在本地被拦。
	send("new generation blocks the replay again", refusedBody, keyOne.ID, userOne.ID, http.StatusForbidden, 0)
}

// TestPolicyReplayOnlyStructuredUpstreamDenials 钉「只认结构化上游政策拒绝」：
// 普通 403/429、通用 invalid_request_error、只在正文里提到政策词的都不写表。
func TestPolicyReplayOnlyStructuredUpstreamDenials(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayErrorDB(t)
	resetPolicyReplayState(t)

	cases := []struct {
		name    string
		marker  string
		status  int
		body    string
		blocked bool
		unified bool
	}{
		{
			name:    "structured cyber policy",
			marker:  "CASE-CYBER",
			status:  http.StatusBadRequest,
			body:    `{"error":{"type":"invalid_request_error","code":"cyber_policy","message":"refused"}}`,
			blocked: true,
		},
		{
			name:    "structured content policy violation",
			marker:  "CASE-CONTENT",
			status:  http.StatusBadRequest,
			body:    `{"error":{"code":"content_policy_violation","message":"refused"}}`,
			blocked: true,
		},
		{
			name:    "structured 403 content policy denial",
			marker:  "CASE-POLICY-403",
			status:  http.StatusForbidden,
			body:    `{"error":{"code":"content_policy_violation","message":"refused"}}`,
			blocked: true,
		},
		{
			name:    "generic invalid_request_error is not a policy code",
			marker:  "CASE-INVALID",
			status:  http.StatusBadRequest,
			body:    `{"error":{"type":"invalid_request_error","message":"bad parameter"}}`,
			blocked: false,
		},
		{
			name:    "plain 403 without a policy envelope",
			marker:  "CASE-403",
			status:  http.StatusForbidden,
			body:    `forbidden`,
			blocked: false,
			unified: true,
		},
		{
			name:    "plain 429 rate limit",
			marker:  "CASE-429",
			status:  http.StatusTooManyRequests,
			body:    `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"slow down"}}`,
			blocked: false,
			unified: true,
		},
		{
			name:    "policy word only inside the message text",
			marker:  "CASE-TEXT",
			status:  http.StatusBadRequest,
			body:    `{"error":{"message":"this looks like cyber_policy to me"}}`,
			blocked: false,
		},
		{
			name:    "invalid_value is a request fault, not a policy denial",
			marker:  "CASE-VALUE",
			status:  http.StatusBadRequest,
			body:    `{"error":{"code":"invalid_value","message":"bad value"}}`,
			blocked: false,
		},
	}

	for _, testCase := range cases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			resetPolicyReplayState(t)
			requestModel := "policy-replay-denial-" + strings.ToLower(testCase.marker)
			upstream, calls := newPolicyReplayUpstream(t,
				map[string]policyReplayUpstreamCase{testCase.marker: {status: testCase.status, body: testCase.body}},
				policyReplayUpstreamCase{status: testCase.status, body: testCase.body},
			)
			channel := newPolicyReplayChannel(t, upstream.URL, "policy-replay-denial-channel-"+strings.ToLower(testCase.marker), requestModel, "policy-replay-denial-upstream-key")
			user := createPolicyReplayUser(t, "policy-replay-denial-user-"+testCase.marker)
			key := createPolicyReplayKey(t, user, "policy-replay-denial-downstream-"+testCase.marker)
			body := `{"model":"` + requestModel + `","messages":[{"role":"user","content":"` + testCase.marker + ` payload"}]}`

			send := func(label string, wantStatus int, wantCalls int32) {
				t.Helper()
				rec := sendPolicyReplayChat(t, channel.ID, key.ID, user.ID, body, label, wantStatus, wantCalls, calls)
				if wantStatus == http.StatusServiceUnavailable {
					requireUnifiedOpenAIWire(t, rec.Code, rec.Header(), rec.Body.Bytes())
				}
			}

			publicStatus := testCase.status
			if testCase.unified {
				publicStatus = http.StatusServiceUnavailable
			}
			send("first attempt", publicStatus, 1)
			if testCase.blocked {
				send("replay is blocked locally", http.StatusForbidden, 0)
				return
			}
			send("replay still reaches upstream", publicStatus, 1)
			// 真的没有落表：按同一份正文查一次短期表。
			digest, ok := requestaudit.PolicyReplayDigest("application/json", []byte(body))
			if !ok {
				t.Fatal("测试正文必须能算出指纹")
			}
			if _, hit := requestaudit.PolicyReplay.Lookup(user.ID, digest); hit {
				t.Fatal("非政策失败不能写拦截表")
			}
		})
	}
}

func TestPolicyReplayRealtimePerRound(t *testing.T) {
	for _, tc := range []struct {
		name      string
		update    bool
		refusal   string
		wantType  string
		wantBlock bool
	}{
		{"session-update", true, `{"type":"error","error":{"event_id":"first-round","code":"cyber_policy"}}`, "error", true},
		{"response-failed", false, `{"type":"response.failed","event_id":"server-failure","response":{"id":"fixture-response","status":"failed","status_details":{"error":{"code":"generic","type":"cyber_policy"}}}}`, "response.failed", true},
		{"response-failed-without-id", false, `{"type":"response.failed","response":{"error":{"code":"cyber_policy"}}}`, "response.failed", true},
		{"response-failed-non-policy", false, `{"type":"response.failed","response":{"error":{"code":"not_cyber_policy","message":"cyber_policy"}}}`, "response.failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayErrorDB(t)
			resetPolicyReplayState(t)
			audits := startEntranceReplayAudit(t, ctx)
			owner := seedRequestLimitUser(t, ctx)
			var business atomic.Int32
			up := newFakeRealtimeUpstream(t, 0, nil, func(conn *websocket.Conn, mt int, data []byte) {
				var frame struct {
					Type string `json:"type"`
				}
				if mt != websocket.TextMessage || json.Unmarshal(data, &frame) != nil {
					t.Error("expected a text frame")
					return
				}
				var reply string
				switch frame.Type {
				case "session.update":
					reply = `{"type":"session.updated","session":{"voice":"fixture-voice"}}`
				case "response.create":
					if business.Add(1) == 1 {
						reply = tc.refusal
					} else {
						reply = `{"type":"response.done","response":{"id":"fixture-unblocked","status":"completed"}}`
					}
				default:
					t.Errorf("unexpected frame type %q", frame.Type)
					return
				}
				if err := conn.WriteMessage(websocket.TextMessage, []byte(reply)); err != nil {
					t.Errorf("write fake realtime reply: %v", err)
				}
			})
			createRawProtocolGroup(t, ctx, up.srv.URL, GrokRealtimeDefaultModel, "grok-voice-3.0", "fixture-rt-key")
			dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
			conn, _, err := dialer.Dial(realtimeWSURL(newRealtimeGateway(t, owner.ID), ""), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			send := func(frame string) map[string]any {
				t.Helper()
				if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
					t.Fatal(err)
				}
				ev, err := readRealtimeEvent(t, conn, 3*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				return ev
			}
			const body = `{"conversation":"none","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"A postcard from the garden."}]}]}`
			if ev := send(`{"type":"response.create","event_id":"first-round","response":` + body + `}`); ev["type"] != tc.wantType || business.Load() != 1 {
				t.Fatalf("first refusal: event=%v business=%d", ev, business.Load())
			}
			if tc.update {
				if ev := send(`{"type":"session.update","event_id":"voice-config","session":{"voice":"fixture-voice"}}`); ev["type"] != "session.updated" {
					t.Fatalf("configuration not forwarded normally: %v", ev)
				}
			}
			beforeBusiness, beforeAudit := business.Load(), audits.Load()
			replay := send(`{"type":"response.create","event_id":"retry-round","response":` + body + `}`)
			b, a := business.Load()-beforeBusiness, audits.Load()-beforeAudit
			if !tc.wantBlock {
				if b != 1 || a != 0 || replay["type"] != "response.done" {
					t.Errorf("non-policy replay: event=%v delta=(%d,%d), want response.done and (1,0)", replay, b, a)
				}
				return
			}
			if b != 0 || a != 0 {
				t.Errorf("replay delta: business=%d audit=%d, want (0,0)", b, a)
			}
			detail, _ := replay["error"].(map[string]any)
			if replay["type"] != "error" || detail["code"] != "cyber_policy" || detail["message"] != entranceReplaySafeMessage {
				t.Errorf("expected a local policy error, got %v", replay)
			}
		})
	}
}

func TestPolicyReplayRealtimeDoesNotAttributeAmbiguousFailure(t *testing.T) {
	rounds := newRealtimeReplayRounds()
	plan := loadPolicyReplayPlan(42, 7, "application/json", []byte(`{"input":"a postcard"}`))
	rounds.sent("response.create", "complete", plan)
	rounds.sent("response.create", "fragment", nil)
	var ev grokRealtimeEvent
	if err := json.Unmarshal([]byte(`{"type":"response.failed","event_id":"complete","response":{"id":"server-response","error":{"code":"cyber_policy"}}}`), &ev); err != nil {
		t.Fatal(err)
	}
	if got, _ := rounds.upstream(&ev, grokRealtimeResponseTerminalOf(&ev)); got != nil {
		t.Fatal("server event_id is not a client event reference and two rounds are pending")
	}
}

func TestPolicyReplayRaceWindowUsesEarliestStructuredFailure(t *testing.T) {
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, policyReplayRefusalBody)
	}))
	t.Cleanup(fast.Close)
	slowStarted := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(slowStarted)
		select {
		case <-r.Context().Done():
			return
		case <-release:
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, policyReplayRefusalBody)
	}))
	t.Cleanup(slow.Close)
	_, req, fastChannel := setupRaceTestRequest(t, fast.URL)
	resetPolicyReplayState(t)
	// A fallback to the store clock must not pass the observation-time check.
	requestaudit.PolicyReplay.SetClock(func() time.Time { return time.Now().Add(2 * time.Minute) })
	plan := loadPolicyReplayPlan(42, 7, "application/json", []byte(`{"input":"a postcard"}`))
	req.policyReplay = plan
	slowChannel := *fastChannel
	slowChannel.ID = fastChannel.ID + 1
	slowChannel.BaseUrls = []dbmodel.BaseUrl{{URL: slow.URL}}
	done := make(chan struct{})
	startedAt := time.Now()
	go func() {
		defer close(done)
		runRaceContenders(req, []raceContender{
			{channel: fastChannel, key: dbmodel.ChannelKey{ID: 1, ChannelID: fastChannel.ID, Enabled: true, ChannelKey: "fast-fixture"}, internalRequest: req.internalRequest, runtimeModel: req.requestModel},
			{channel: &slowChannel, key: dbmodel.ChannelKey{ID: 2, ChannelID: slowChannel.ID, Enabled: true, ChannelKey: "slow-fixture"}, internalRequest: req.internalRequest, runtimeModel: req.requestModel},
		}, "chat", 30)
	}()
	defer func() {
		unblock()
		<-done
	}()
	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("slow contender never reached the upstream")
	}

	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	var first requestaudit.PolicyReplayEntry
	for first.BlockID == "" {
		select {
		case <-done:
			t.Fatal("wave completed before the held contender was released")
		case <-deadline:
			t.Fatal("early refusal did not become visible while another contender was pending")
		case <-tick.C:
			first, _ = plan.entry()
		}
	}
	if first.FirstSeen.Before(startedAt) || first.FirstSeen.After(time.Now()) || !first.ExpiresAt.Equal(first.FirstSeen.Add(requestaudit.PolicyReplayTTL)) {
		t.Fatalf("race recorded wrong first refusal window: %+v", first)
	}
	unblock()
	<-done
	if after, ok := plan.entry(); !ok || after.BlockID != first.BlockID || after.ExpiresAt != first.ExpiresAt {
		t.Fatalf("second refusal changed the first window: before=%+v after=%+v hit=%v", first, after, ok)
	}
}

// TestPolicyReplaySSEDenialIsAttributable 钉 SSE 带内拒绝的归因口径：流内错误帧里
// 解析出来的政策码同样是「结构化上游拒绝」（evidence 层，不动救援规则）。
func TestPolicyReplaySSEDenialIsAttributable(t *testing.T) {
	setupRelayErrorDB(t)
	for _, tc := range []struct{ event, category string }{
		{`{"type":"error","error":{"code":"cyber_policy","message":"refused"}}`, "cyber_policy"},
		{`{"type":"response.failed","response":{"error":{"code":"generic","type":"cyber_policy"}}}`, "cyber_policy"},
		{`{"type":"error","error":{"code":"rate_limit_exceeded","message":"slow down"}}`, ""},
		{`{"type":"error","message":"diagnostic code: cyber_policy, type: content_policy"}`, ""},
	} {
		_, err := (&openai.ResponseOutbound{}).TransformStream(context.Background(), []byte(tc.event))
		if err == nil {
			t.Fatalf("fixture must produce a terminal stream error: %s", tc.event)
		}
		wrapped := &localRelayError{status: http.StatusBadGateway, message: "failed to transform stream event: " + err.Error(), cause: err}
		got, ok := errorjudge.StructuredPolicyDenial(failureEvidenceFromError(wrapped, 0, false, false))
		if got != tc.category || ok != (tc.category != "") {
			t.Errorf("%s: category=%q ok=%v, want %q", tc.event, got, ok, tc.category)
		}
	}
	for _, body := range []string{
		`{"error":{"code":"generic","type":"cyber_policy"}}`,
		`{"error":{"code":403,"type":"cyber_policy"}}`,
	} {
		upstream := newUpstreamError(http.StatusForbidden, []byte(body))
		if got, ok := errorjudge.StructuredPolicyDenial(failureEvidenceFromError(upstream, http.StatusForbidden, false, false)); !ok || got != "cyber_policy" {
			t.Fatalf("generic HTTP code obscured policy type: category=%q ok=%v", got, ok)
		}
	}
}

// TestPolicyReplayRealtimeSessionConfigFingerprint 钉 round 4 口径（Fusion 18:26）：
// 轮次指纹 = 当前生效会话配置 + 本轮完整有序内容。同轮内容换 instructions 不拦、
// 原样重发才拦。
func TestPolicyReplayRealtimeSessionConfigFingerprint(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	resetPolicyReplayState(t)
	audits := startEntranceReplayAudit(t, ctx)
	owner := seedRequestLimitUser(t, ctx)
	var business atomic.Int32
	up := newFakeRealtimeUpstream(t, 0, nil, func(conn *websocket.Conn, mt int, data []byte) {
		var frame struct {
			Type string `json:"type"`
		}
		if mt != websocket.TextMessage || json.Unmarshal(data, &frame) != nil {
			t.Error("expected a text frame")
			return
		}
		var reply string
		switch frame.Type {
		case "session.update":
			reply = `{"type":"session.updated","session":{"voice":"fixture-voice"}}`
		case "response.create":
			if business.Add(1) == 1 {
				reply = `{"type":"error","error":{"event_id":"first-round","code":"cyber_policy"}}`
			} else {
				reply = `{"type":"response.done","response":{"id":"fixture-unblocked","status":"completed"}}`
			}
		default:
			t.Errorf("unexpected frame type %q", frame.Type)
			return
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(reply)); err != nil {
			t.Errorf("write fake realtime reply: %v", err)
		}
	})
	createRawProtocolGroup(t, ctx, up.srv.URL, GrokRealtimeDefaultModel, "grok-voice-3.0", "fixture-rt-key")
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	conn, _, err := dialer.Dial(realtimeWSURL(newRealtimeGateway(t, owner.ID), ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	send := func(frame string) map[string]any {
		t.Helper()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
			t.Fatal(err)
		}
		ev, err := readRealtimeEvent(t, conn, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	// 先生效 instructions=A 的会话配置，再发第一轮——被拒、指纹含 instructions=A。
	if ev := send(`{"type":"session.update","event_id":"cfg-a","session":{"instructions":"be terse","voice":"fixture-voice"}}`); ev["type"] != "session.updated" {
		t.Fatalf("session config A not applied: %v", ev)
	}
	const body = `{"conversation":"none","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"A postcard from the garden."}]}]}`
	if ev := send(`{"type":"response.create","event_id":"first-round","response":` + body + `}`); ev["type"] != "error" || business.Load() != 1 {
		t.Fatalf("first refusal: event=%v business=%d", ev, business.Load())
	}
	// 同内容但换 instructions=B：不是同一请求，必须到达上游（business+1）。
	if ev := send(`{"type":"session.update","event_id":"cfg-b","session":{"instructions":"be verbose","voice":"fixture-voice"}}`); ev["type"] != "session.updated" {
		t.Fatalf("session config B not applied: %v", ev)
	}
	beforeBusiness, beforeAudit := business.Load(), audits.Load()
	replay := send(`{"type":"response.create","event_id":"retry-other-context","response":` + body + `}`)
	if b, a := business.Load()-beforeBusiness, audits.Load()-beforeAudit; b != 1 || a != 0 || replay["type"] != "response.done" {
		t.Fatalf("different instructions must reach upstream: event=%v delta=(%d,%d), want response.done (1,0)", replay, b, a)
	}
	// 切回 instructions=A：与首拒同上下文同内容，本地拦（0,0）。
	if ev := send(`{"type":"session.update","event_id":"cfg-a2","session":{"instructions":"be terse","voice":"fixture-voice"}}`); ev["type"] != "session.updated" {
		t.Fatalf("session config A2 not applied: %v", ev)
	}
	beforeBusiness, beforeAudit = business.Load(), audits.Load()
	replay = send(`{"type":"response.create","event_id":"retry-same-context","response":` + body + `}`)
	if b, a := business.Load()-beforeBusiness, audits.Load()-beforeAudit; b != 0 || a != 0 {
		t.Fatalf("same context replay must be blocked locally: delta=(%d,%d), want (0,0)", b, a)
	}
	detail, _ := replay["error"].(map[string]any)
	if replay["type"] != "error" || detail["code"] != "cyber_policy" || detail["message"] != entranceReplaySafeMessage {
		t.Fatalf("expected a local policy error, got %v", replay)
	}
}

// TestPolicyReplayRaceTentativeRevokedOnWinnerDelivery 钉 round 4 竞速口径：
// 输家拒绝写暂定项（立即生效），赢家成功交付后撤销——同内容可以再去上游。
func TestPolicyReplayRaceTentativeRevokedOnWinnerDelivery(t *testing.T) {
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, policyReplayRefusalBody)
	}))
	t.Cleanup(refusing.Close)
	winning := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"win","choices":[{"message":{"role":"assistant","content":"real answer"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(winning.Close)
	_, req, fastChannel := setupRaceTestRequest(t, refusing.URL)
	resetPolicyReplayState(t)
	plan := loadPolicyReplayPlan(42, 7, "application/json", []byte(`{"input":"a postcard"}`))
	req.policyReplay = plan
	winnerChannel := *fastChannel
	winnerChannel.ID = fastChannel.ID + 1
	winnerChannel.BaseUrls = []dbmodel.BaseUrl{{URL: winning.URL}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runRaceContenders(req, []raceContender{
			{channel: fastChannel, key: dbmodel.ChannelKey{ID: 1, ChannelID: fastChannel.ID, Enabled: true, ChannelKey: "fast-fixture"}, internalRequest: req.internalRequest, runtimeModel: req.requestModel},
			{channel: &winnerChannel, key: dbmodel.ChannelKey{ID: 2, ChannelID: winnerChannel.ID, Enabled: true, ChannelKey: "winner-fixture"}, internalRequest: req.internalRequest, runtimeModel: req.requestModel},
		}, "chat", 30)
	}()
	<-done
	// 波次结算在独立 goroutine（wg.Wait 后执行）：轮询等撤销定案，最长 2 秒。
	// 赢家交付 ⇒ 暂定项撤销，表内无此指纹。
	deadline := time.Now().Add(2 * time.Second)
	for {
		if entry, hit := requestaudit.PolicyReplay.Lookup(42, plan.digest); !hit {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("tentative refusal must be revoked after winner delivery, still present: %+v", entry)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestPolicyReplayRaceTentativeConfirmedOnAllFail 钉全败转正：两个候选都被政策拒绝，
// 暂定项转正、同内容重发被拦。
func TestPolicyReplayRaceTentativeConfirmedOnAllFail(t *testing.T) {
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, policyReplayRefusalBody)
	}))
	t.Cleanup(refusing.Close)
	refusing2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, policyReplayRefusalBody)
	}))
	t.Cleanup(refusing2.Close)
	_, req, fastChannel := setupRaceTestRequest(t, refusing.URL)
	resetPolicyReplayState(t)
	plan := loadPolicyReplayPlan(42, 7, "application/json", []byte(`{"input":"a postcard"}`))
	req.policyReplay = plan
	second := *fastChannel
	second.ID = fastChannel.ID + 1
	second.BaseUrls = []dbmodel.BaseUrl{{URL: refusing2.URL}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runRaceContenders(req, []raceContender{
			{channel: fastChannel, key: dbmodel.ChannelKey{ID: 1, ChannelID: fastChannel.ID, Enabled: true, ChannelKey: "fast-fixture"}, internalRequest: req.internalRequest, runtimeModel: req.requestModel},
			{channel: &second, key: dbmodel.ChannelKey{ID: 2, ChannelID: second.ID, Enabled: true, ChannelKey: "second-fixture"}, internalRequest: req.internalRequest, runtimeModel: req.requestModel},
		}, "chat", 30)
	}()
	<-done
	entry, hit := requestaudit.PolicyReplay.Lookup(42, plan.digest)
	if !hit {
		t.Fatal("all-fail wave must confirm the tentative refusal")
	}
	if entry.Tentative {
		t.Fatal("entry must be confirmed (not tentative) after all contenders failed")
	}
}

// TestPolicyReplayRealtimeSessionPartialUpdateMerge 钉 SWE-2 19:25 两条：
// session.update 是部分更新——只提 voice 的第二次 update 不丢前次 instructions（深合并）；
// modalities 计入指纹白名单——只换 modalities 就是不同上下文，同内容不拦。
func TestPolicyReplayRealtimeSessionPartialUpdateMerge(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	resetPolicyReplayState(t)
	audits := startEntranceReplayAudit(t, ctx)
	owner := seedRequestLimitUser(t, ctx)
	var business atomic.Int32
	up := newFakeRealtimeUpstream(t, 0, nil, func(conn *websocket.Conn, mt int, data []byte) {
		var frame struct {
			Type string `json:"type"`
		}
		if mt != websocket.TextMessage || json.Unmarshal(data, &frame) != nil {
			t.Error("expected a text frame")
			return
		}
		var reply string
		switch frame.Type {
		case "session.update":
			reply = `{"type":"session.updated","session":{"voice":"fixture-voice"}}`
		case "response.create":
			if business.Add(1) == 1 {
				reply = `{"type":"error","error":{"event_id":"first-round","code":"cyber_policy"}}`
			} else {
				reply = `{"type":"response.done","response":{"id":"fixture-unblocked","status":"completed"}}`
			}
		default:
			t.Errorf("unexpected frame type %q", frame.Type)
			return
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(reply)); err != nil {
			t.Errorf("write fake realtime reply: %v", err)
		}
	})
	createRawProtocolGroup(t, ctx, up.srv.URL, GrokRealtimeDefaultModel, "grok-voice-3.0", "fixture-rt-key")
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	conn, _, err := dialer.Dial(realtimeWSURL(newRealtimeGateway(t, owner.ID), ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	send := func(frame string) map[string]any {
		t.Helper()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
			t.Fatal(err)
		}
		ev, err := readRealtimeEvent(t, conn, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	const body = `{"conversation":"none","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"A postcard from the garden."}]}]}`
	// instructions=X 生效后发第一轮：被拒，指纹含 instructions=X。
	if ev := send(`{"type":"session.update","event_id":"cfg-1","session":{"instructions":"be terse"}}`); ev["type"] != "session.updated" {
		t.Fatalf("session cfg-1 not applied: %v", ev)
	}
	if ev := send(`{"type":"response.create","event_id":"first-round","response":` + body + `}`); ev["type"] != "error" || business.Load() != 1 {
		t.Fatalf("first refusal: event=%v business=%d", ev, business.Load())
	}
	// 第二次 update 只提 voice（部分更新）：深合并必须保住 instructions=X——
	// 同内容仍是同上下文，本地拦（0,0）。若整帧替换，instructions 丢失会放行上游。
	if ev := send(`{"type":"session.update","event_id":"cfg-2","session":{"voice":"alloy"}}`); ev["type"] != "session.updated" {
		t.Fatalf("session cfg-2 not applied: %v", ev)
	}
	beforeBusiness, beforeAudit := business.Load(), audits.Load()
	replay := send(`{"type":"response.create","event_id":"retry-after-voice-only","response":` + body + `}`)
	if b, a := business.Load()-beforeBusiness, audits.Load()-beforeAudit; b != 0 || a != 0 {
		t.Fatalf("partial update must keep instructions (deep merge): delta=(%d,%d), want (0,0), event=%v", b, a, replay)
	}
	if replay["type"] != "error" {
		t.Fatalf("expected local policy error, got %v", replay)
	}
	// 只换 modalities：白名单成员变了就是不同上下文，同内容必须到达上游（1,0）。
	if ev := send(`{"type":"session.update","event_id":"cfg-3","session":{"modalities":["text"]}}`); ev["type"] != "session.updated" {
		t.Fatalf("session cfg-3 not applied: %v", ev)
	}
	beforeBusiness, beforeAudit = business.Load(), audits.Load()
	replay = send(`{"type":"response.create","event_id":"retry-other-modalities","response":` + body + `}`)
	if b, a := business.Load()-beforeBusiness, audits.Load()-beforeAudit; b != 1 || a != 0 || replay["type"] != "response.done" {
		t.Fatalf("different modalities must reach upstream: event=%v delta=(%d,%d), want response.done (1,0)", replay, b, a)
	}
}
