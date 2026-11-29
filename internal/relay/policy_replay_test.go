package relay

// policy_replay_test.go —— 同用户同内容重发本地拒绝（next-1130 第 2 件）的端到端用例。
//
// 用例分工：
//   - TestPolicyReplayBlocksBeforeAnyUpstream：计数矩阵（首次拒绝 1 次业务上游；同 Key /
//     同用户另一把 Key / 9m59s 命中都是 0 次；别的用户、10m 到期、管理员解除后各 +1）；
//   - TestPolicyReplayExactOrderedContent：指纹口径（JSON 重排同义命中、24 KB 之外有差异
//     不命中、顺序变了不命中）；
//   - TestPolicyReplayOnlyStructuredUpstreamDenials：只有结构化上游政策拒绝才写表
//     （普通 403/429、正文里带政策词、通用 invalid_request_error 都不写）；
//   - TestPolicyReplaySSEDenialIsAttributable：SSE 带内拒绝同样可归因（evidence 层）。
//
// 指纹与假时钟的细粒度口径在 requestaudit 包（policy_replay_test.go）；管理员解除的
// 验收在 handlers 包（policy_replay_admin_test.go）。

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/relay/errorjudge"
	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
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
		APIKey:  "sk-octopus-" + name,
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

// TestPolicyReplayBlocksBeforeAnyUpstream 是计划里的计数矩阵。
func TestPolicyReplayBlocksBeforeAnyUpstream(t *testing.T) {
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

// TestPolicyReplayExactOrderedContent 钉端到端只认「完整有序内容」：
// JSON 重排同义命中；24 KB 之外有差异、消息顺序变了都不命中。
func TestPolicyReplayExactOrderedContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayErrorDB(t)
	resetPolicyReplayState(t)

	const requestModel = "policy-replay-order-model"
	upstream, calls := newPolicyReplayUpstream(t, nil, policyReplayUpstreamCase{status: http.StatusBadRequest, body: policyReplayRefusalBody})
	channel := newPolicyReplayChannel(t, upstream.URL, "policy-replay-order-channel", requestModel, "policy-replay-order-upstream-key")
	user := createPolicyReplayUser(t, "policy-replay-order-user")
	key := createPolicyReplayKey(t, user, "policy-replay-order-downstream-key")

	modelPrefix := `{"model":"` + requestModel + `","messages":`
	longPrefix := strings.Repeat("A", 25<<10)

	cases := []struct {
		name       string
		first      string
		second     string
		wantStatus int
		wantCalls  int32
	}{
		{
			name:       "JSON key order does not change the content",
			first:      modelPrefix + `[{"role":"user","content":"REFUSE-ORDER same words"}]}`,
			second:     modelPrefix + `[{"content":"REFUSE-ORDER same words","role":"user"}]}`,
			wantStatus: http.StatusForbidden,
			wantCalls:  0,
		},
		{
			name:       "difference beyond the 24KB audit sample counts as different content",
			first:      modelPrefix + `[{"role":"user","content":"REFUSE-LONG ` + longPrefix + `-first"}]}`,
			second:     modelPrefix + `[{"role":"user","content":"REFUSE-LONG ` + longPrefix + `-second"}]}`,
			wantStatus: http.StatusBadRequest,
			wantCalls:  1,
		},
		{
			name:       "message order change counts as different content",
			first:      modelPrefix + `[{"role":"user","content":"REFUSE-A one"},{"role":"user","content":"REFUSE-B two"}]}`,
			second:     modelPrefix + `[{"role":"user","content":"REFUSE-B two"},{"role":"user","content":"REFUSE-A one"}]}`,
			wantStatus: http.StatusBadRequest,
			wantCalls:  1,
		},
	}

	for _, testCase := range cases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			sendPolicyReplayChat(t, channel.ID, key.ID, user.ID, testCase.first, "first attempt", http.StatusBadRequest, 1, calls)
			sendPolicyReplayChat(t, channel.ID, key.ID, user.ID, testCase.second, "replay", testCase.wantStatus, testCase.wantCalls, calls)
		})
	}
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
		},
		{
			name:    "plain 429 rate limit",
			marker:  "CASE-429",
			status:  http.StatusTooManyRequests,
			body:    `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"slow down"}}`,
			blocked: false,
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
			channel := newPolicyReplayChannel(t, upstream.URL, "policy-replay-denial-channel", requestModel, "policy-replay-denial-upstream-key")
			user := createPolicyReplayUser(t, "policy-replay-denial-user-"+testCase.marker)
			key := createPolicyReplayKey(t, user, "policy-replay-denial-downstream-"+testCase.marker)
			body := `{"model":"` + requestModel + `","messages":[{"role":"user","content":"` + testCase.marker + ` payload"}]}`

			send := func(label string, wantStatus int, wantCalls int32) {
				t.Helper()
				sendPolicyReplayChat(t, channel.ID, key.ID, user.ID, body, label, wantStatus, wantCalls, calls)
			}

			send("first attempt", testCase.status, 1)
			if testCase.blocked {
				send("replay is blocked locally", http.StatusForbidden, 0)
				return
			}
			send("replay still reaches upstream", testCase.status, 1)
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

// TestPolicyReplaySSEDenialIsAttributable 钉 SSE 带内拒绝的归因口径：流内错误帧里
// 解析出来的政策码同样是「结构化上游拒绝」（evidence 层，不动救援规则）。
func TestPolicyReplaySSEDenialIsAttributable(t *testing.T) {
	setupRelayErrorDB(t)
	// 流内错误在 relay 里的形状是 "responses stream failed: <解析出来的字段>"，
	// failureEvidenceFromError 从里面抽出 code/type（见 errorjudge_bridge.go）。
	streamErr := fmt.Errorf("responses stream failed: error event: code: cyber_policy, message: refused")
	category, ok := errorjudge.StructuredPolicyDenial(failureEvidenceFromError(streamErr, 0, false, false))
	if !ok || category != "cyber_policy" {
		t.Fatalf("SSE 带内政策拒绝必须可归因，got category=%q ok=%v", category, ok)
	}
	plainErr := fmt.Errorf("responses stream failed: error event: code: rate_limit_exceeded, message: slow down")
	if category, ok := errorjudge.StructuredPolicyDenial(failureEvidenceFromError(plainErr, 0, false, false)); ok {
		t.Fatalf("SSE 带内普通错误不能当政策拒绝，got %q", category)
	}
}
