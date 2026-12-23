package relay

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func resetRequestStateForTest() {
	stateMu.Lock()
	defer stateMu.Unlock()
	stateRequests = make(map[uint64]*RequestState)
	for sub := range stateWatchers {
		sub.unregisterLocked()
	}
	stateWatchers = make(map[*stateSubscription]struct{})
	finishedQueue = nil
	stopFinishedSweepLocked()
	liveFinishedRetentionSec.Store(0)
	stateIDSeq.Store(0)
}

func TestRequestStateCancelIsBoundBeforePublication(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	ctx, cancel := context.WithCancel(context.Background())
	state := newRequestStateWithCancel("model-a", "responses", 11, 101, cancel)
	if err := CancelRunningRequest(state.ID, state.StartedAt); err != nil {
		t.Fatalf("cancel before consumer registration: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("expected initial-state cancellation to reach context")
	}
}

func TestRequestStateSnapshotFiltersNormalUsers(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	first := newRequestState("model-a", "responses", 11, 101)
	second := newRequestState("model-b", "messages", 22, 202)

	userSnapshot := GetRequestStateSnapshotForUser(11, false)
	if len(userSnapshot) != 1 || userSnapshot[0].ID != first.ID {
		t.Fatalf("normal user snapshot = %+v, want only request %d", userSnapshot, first.ID)
	}
	adminSnapshot := GetRequestStateSnapshotForUser(0, true)
	if len(adminSnapshot) != 2 {
		t.Fatalf("admin snapshot length = %d, want 2 (second id %d)", len(adminSnapshot), second.ID)
	}
}

func TestRequestStatePublishesRunningRoundImmediately(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := SubscribeRequestState(ctx)
	defer UnsubscribeRequestState(updates)

	state := newRequestState("model-a", "responses", 11, 101)
	initial := waitFrame(t, updates)
	if initial.ID != state.ID || initial.Status != "running" {
		t.Fatalf("initial update = %+v, want running request %d", initial, state.ID)
	}
	state.startRound("channel-1", "mapped-model")
	round := waitFrame(t, updates)
	if !round.Sending || round.Round != 1 || round.TargetChannel != "channel-1" {
		t.Fatalf("round update = %+v, want channel-1 sending round 1", round)
	}
}

// 名字必须在首次 running 广播之前就位：订阅者收到的第一条快照就该带用户名/Key 名，
// 而不是先来一条空名、事后再补一口气（那会让「实时」标签先闪一下 #ID 再变成名字）。
func TestRequestStatePublishedRunningCarriesOwnerNamesBeforeBroadcast(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := SubscribeRequestState(ctx)
	defer UnsubscribeRequestState(updates)

	state := newRequestStateWithNames("model-a", "responses", 11, 101, requestOwnerNames{User: "alice", APIKey: "prod-key"}, nil)
	initial := waitFrame(t, updates)
	if initial.ID != state.ID || initial.Status != "running" {
		t.Fatalf("initial update = %+v, want running request %d", initial, state.ID)
	}
	if initial.UserName != "alice" || initial.APIKeyName != "prod-key" {
		t.Fatalf("first published names = %q/%q, want alice/prod-key", initial.UserName, initial.APIKeyName)
	}
}

// 名字不是路由信息：脱敏保留名字，但上游渠道/模型/attempts/原始错误/救援关联照旧不给普通用户。
func TestRequestStateRedactionKeepsOwnNamesAndHidesRouting(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	state := newRequestStateWithNames("model-a", "responses", 11, 101, requestOwnerNames{User: "alice", APIKey: "prod-key"}, nil)
	state.startRound("channel-secret", "upstream-model")
	state.finishRound("upstream exploded", 1200)

	userView := RedactRequestState(state, false)
	if userView == nil {
		t.Fatal("redacted snapshot is nil")
	}
	if userView.UserName != "alice" || userView.APIKeyName != "prod-key" {
		t.Fatalf("names must survive redaction: %q/%q", userView.UserName, userView.APIKeyName)
	}
	if userView.TargetChannel != "" || userView.TargetModel != "" || userView.Error != "" || userView.Attempts != nil || userView.InterventionID != "" || userView.Rescuable {
		t.Fatalf("routing/error fields must stay hidden for normal users: %+v", userView)
	}
	adminView := RedactRequestState(state, true)
	if adminView.TargetChannel != "channel-secret" || len(adminView.Attempts) != 1 || adminView.APIKeyName != "prod-key" {
		t.Fatalf("admin view must keep routing plus names: %+v", adminView)
	}
}

// 同名不是身份：两个用户叫同一个名字，普通用户也只能看到自己那一行（归属只认 UserID）。
func TestRequestStateSnapshotIsolatesOtherUsersEvenWithSameName(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	mine := newRequestStateWithNames("model-a", "responses", 11, 101, requestOwnerNames{User: "alice", APIKey: "prod-key"}, nil)
	theirs := newRequestStateWithNames("model-b", "messages", 22, 202, requestOwnerNames{User: "alice", APIKey: "prod-key"}, nil)

	userSnapshot := GetRequestStateSnapshotForUser(11, false)
	if len(userSnapshot) != 1 || userSnapshot[0].ID != mine.ID {
		t.Fatalf("normal user snapshot = %+v, want only request %d", userSnapshot, mine.ID)
	}
	if userSnapshot[0].UserName != "alice" {
		t.Fatalf("own name must still be visible: %q", userSnapshot[0].UserName)
	}
	adminSnapshot := GetRequestStateSnapshotForUser(0, true)
	if len(adminSnapshot) != 2 {
		t.Fatalf("admin snapshot length = %d, want 2 (both %d and %d)", len(adminSnapshot), mine.ID, theirs.ID)
	}
}

// 实际下发给浏览器的 JSON：有名字就带名字，没名字就靠 omitempty 整条不出现；
// 并且快照里没有任何承载原始密钥的字段（凭据根本不进这条链路）。
func TestRequestStateJSONCarriesNamesOnlyWhenKnown(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	named := newRequestStateWithNames("model-a", "responses", 11, 101, requestOwnerNames{User: "alice", APIKey: "prod-key"}, nil)
	namedPayload, err := json.Marshal(RedactRequestState(named, false))
	if err != nil {
		t.Fatalf("marshal named snapshot: %v", err)
	}
	var namedFields map[string]any
	if err := json.Unmarshal(namedPayload, &namedFields); err != nil {
		t.Fatalf("unmarshal named snapshot: %v", err)
	}
	if namedFields["user_name"] != "alice" || namedFields["api_key_name"] != "prod-key" {
		t.Fatalf("named snapshot fields = %v, want user_name/api_key_name present", namedFields)
	}
	if namedFields["user_id"] != float64(11) || namedFields["api_key_id"] != float64(101) {
		t.Fatalf("owner ids must still be published: %v", namedFields)
	}
	// 只允许名字字段：任何承载原始 Key / 认证头 / 凭据的键都不许出现。
	for _, forbidden := range []string{"api_key", "authorization", "credential", "secret", "token"} {
		if _, ok := namedFields[forbidden]; ok {
			t.Fatalf("snapshot must not carry a %q field: %s", forbidden, namedPayload)
		}
	}

	unnamed := newRequestState("model-a", "responses", 11, 101)
	unnamedPayload, err := json.Marshal(RedactRequestState(unnamed, false))
	if err != nil {
		t.Fatalf("marshal unnamed snapshot: %v", err)
	}
	for _, omitted := range []string{"user_name", "api_key_name"} {
		if strings.Contains(string(unnamedPayload), omitted) {
			t.Fatalf("unnamed snapshot must omit %q: %s", omitted, unnamedPayload)
		}
	}
}

// 客户端识别（UA + 稳定标签）也必须赶上首条 running 广播，不能事后补发或重复广播。
func TestRequestStateFirstPublishedCarriesClientIdentity(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := SubscribeRequestState(ctx)
	defer UnsubscribeRequestState(updates)

	state := newRequestStateWithNames("model-a", "responses", 11, 101, requestOwnerNames{
		User: "alice", APIKey: "prod-key", UserAgent: "claude-cli/2.1.12",
	}, nil)
	initial := waitFrame(t, updates)
	if initial.ID != state.ID || initial.Status != "running" {
		t.Fatalf("first update = %+v, want running request %d", initial, state.ID)
	}
	if initial.RequestUserAgent != "claude-cli/2.1.12" || initial.ClientLabel != "Claude Code" {
		t.Fatalf("first published client identity = %q/%q, want claude-cli/2.1.12/Claude Code",
			initial.RequestUserAgent, initial.ClientLabel)
	}
}

// UA 与日志同口径：512 rune 截断（多字节不切半），标签按截断后的值解析。
func TestRequestStateTruncatesClientUserAgentAt512Runes(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	longUA := "claude-cli/" + strings.Repeat("客", 600)
	state := newRequestStateWithNames("model-a", "responses", 11, 101, requestOwnerNames{UserAgent: longUA}, nil)
	if got := len([]rune(state.RequestUserAgent)); got != 512 {
		t.Fatalf("stored user agent length = %d runes, want 512", got)
	}
	if state.ClientLabel != "Claude Code" {
		t.Fatalf("client label = %q, want Claude Code", state.ClientLabel)
	}
}

// 没有 UA（内部调用/旧构造路径）时两个字段都空：omitempty 整条不下发，也不猜标签。
func TestRequestStateWithoutUserAgentHasNoClientIdentity(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	state := newRequestState("model-a", "responses", 11, 101)
	if state.RequestUserAgent != "" || state.ClientLabel != "" {
		t.Fatalf("client identity without UA = %q/%q, want empty", state.RequestUserAgent, state.ClientLabel)
	}
	payload, err := json.Marshal(RedactRequestState(state, true))
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	for _, omitted := range []string{"request_user_agent", "client_label"} {
		if strings.Contains(string(payload), omitted) {
			t.Fatalf("snapshot without UA must omit %q: %s", omitted, payload)
		}
	}
}
