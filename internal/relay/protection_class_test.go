package relay

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
)

func TestProtectionOutageAllowlist(t *testing.T) {
	for _, tc := range []struct {
		status int
		err    error
		wait   time.Duration
		want   ProtectionClass
	}{
		{502, newUpstreamError(502, []byte("<!DOCTYPE html><html><title>Facebook | Error</title></html>")), 0, protectionOutage},
		{503, newUpstreamError(503, []byte("Temporarily unavailable")), 0, protectionOutage},
		{504, nil, 0, protectionOutage},
		{503, nil, time.Second, protectionRisk},
		{503, errors.New("unknown response"), 0, protectionRisk},
		{0, io.ErrUnexpectedEOF, 0, protectionOutage},
		{0, context.DeadlineExceeded, 0, protectionOutage},
		{0, context.Canceled, 0, protectionRisk},
		{500, nil, 0, protectionRisk},
		{429, nil, 0, protectionRisk},
		{403, nil, 0, protectionRisk},
		{401, nil, 0, protectionRisk},
	} {
		if got := classifyProtection(tc.status, tc.err, tc.wait); got != tc.want {
			t.Errorf("status=%d error=%v wait=%v: %v, want %v", tc.status, tc.err, tc.wait, got, tc.want)
		}
	}
	for _, word := range []string{"risk", "ban", "suspend", "verif", "captcha", "cloudflare", "abuse", "flag",
		"rate limit", "rate_limit", "quota", "too many", "policy", "forbidden", "unauthorized", "denied", "blocked"} {
		body := []byte("<html>overloaded " + strings.ToUpper(word) + "</html>")
		if classifyProtection(503, newUpstreamError(503, body), 0) != protectionRisk {
			t.Errorf("%q did not override an apparent outage", word)
		}
	}
}

func TestProtectionBypassAndCustomHold(t *testing.T) {
	const id = 91762
	defer balancer.ResetChannel(id)
	target := balancer.CircuitProbeTarget{ChannelID: id, KeyID: 1, Model: "m", Endpoint: "chat"}
	for range 3 {
		balancer.RecordProtectedFailure(target, 7, "session", 503, 0, 0, true, true, 120)
	}
	items := []dbmodel.GroupItem{{ChannelID: id, ModelName: "m"}, {ChannelID: id + 1, ModelName: "m"}}
	h := relayHandlerPhases{apiKeyID: 7, clientSessionKey: "session",
		iter: balancer.NewIteratorWithSession(dbmodel.Group{Mode: dbmodel.GroupModeFailover, Items: items}, 7, "m", "session", false)}
	if !h.iter.Next() {
		t.Fatal("no first candidate")
	}
	ch := dbmodel.Channel{ID: id, CircuitMode: dbmodel.CircuitModeGentle, DisableCircuitBreaker: true}
	if !h.protectionSkip(&ch) || h.iter.Attempts()[0].Status != dbmodel.AttemptResting {
		t.Fatal("gentle rest missing from attempts")
	}
	ch.CircuitMode = dbmodel.CircuitModeDirect
	if h.protectionSkip(&ch) {
		t.Fatal("direct must always pass")
	}
	ch.CircuitMode = dbmodel.CircuitModeStandard
	if !h.protectionSkip(&ch) {
		t.Fatal("expected caller backoff")
	}
	h.internalTestChannel = &ch
	if h.protectionSkip(&ch) {
		t.Fatal("manual test skipped")
	}
	h.internalTestChannel = nil
	if !h.iter.Next() || h.protectionSkip(&ch) {
		t.Fatal("last candidate skipped by caller backoff")
	}
	ch.CircuitMode = dbmodel.CircuitModeGentle
	if h.protectionSkip(&ch) {
		t.Fatal("last candidate skipped by gentle rest")
	}
	decision := errorjudge.Decision{RuleID: "custom.hold", Cooldown: time.Minute, KeyEffect: errorjudge.EffectCooldownKey}
	applyErrorDecisionEffects(decision, id, 1, "m", "chat", "", dbmodel.ChannelKey{}, true)
	if tripped, _ := balancer.IsTrippedScoped(id, 1, "m", "chat", ""); tripped {
		t.Fatal("a custom rule imposed a hard hold")
	}
}

// All six bypasses are deliberately inline: exercising their full HTTP stacks
// here would require unrelated media/auth/config fixtures.
func TestMediaBypassesRespectNoBreaker(t *testing.T) {
	for _, name := range []string{"images.go", "images_async.go", "raw_protocol.go", "midjourney.go", "videos.go", "grok_realtime.go"} {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		code := string(body)
		if !strings.Contains(code, "!channel.DisableCircuitBreaker && iter.SkipCircuitBreak(") ||
			strings.Count(code, "if !channel.DisableCircuitBreaker && breakerCounted {") < strings.Count(code, "balancer.RecordFailureWithStatus(") {
			t.Errorf("%s: disabled breaker still eligible", name)
		}
	}
}

// 全关档不做任何自动停用（内置判据与熔断规则一视同仁）；半关/全开保持原判定。
func TestMX16DirectNeverAutoDisables(t *testing.T) {
	for _, tc := range []struct {
		name, mode, rule string
		status           int
		err              error
		drop             bool
	}{
		{"direct temporary rule", "direct", "custom.outage", 503, newUpstreamError(503, []byte("overloaded")), true},
		{"direct strong auth", "direct", "auth.strong_disable_key", 401, newUpstreamError(401, []byte(`{"error":{"code":"invalid_api_key"}}`)), true},
		{"direct forbidden rule", "direct", "custom.rule", 403, newUpstreamError(403, nil), true},
		{"direct rate rule", "direct", "custom.rule", 429, newUpstreamError(429, nil), true},
		{"direct provider wait", "direct", "custom.rule", 503, &upstreamError{statusCode: 503, retryAfter: time.Minute, hasRetryAfter: true}, true},
		{"gentle temporary rule", "gentle", "custom.outage", 503, newUpstreamError(503, []byte("overloaded")), false},
		{"gentle strong auth", "gentle", "auth.strong_disable_key", 401, newUpstreamError(401, []byte(`{"error":{"code":"invalid_api_key"}}`)), false},
		{"standard temporary rule", "standard", "custom.outage", 503, newUpstreamError(503, []byte("overloaded")), false},
		{"standard strong auth", "standard", "auth.strong_disable_key", 401, newUpstreamError(401, []byte(`{"error":{"code":"invalid_api_key"}}`)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := errorjudge.Decision{RuleID: tc.rule, KeyEffect: errorjudge.EffectDisableKey,
				ChannelEffect: errorjudge.EffectDisableChannel, Retry: errorjudge.RetryNone}
			got := localCircuitEffects(&dbmodel.Channel{CircuitMode: tc.mode}, d, tc.status, tc.err)
			want := d
			if tc.drop {
				want.KeyEffect, want.ChannelEffect = errorjudge.EffectNone, errorjudge.EffectNone
			}
			if got != want {
				t.Fatalf("got %+v; want %+v", got, want)
			}
		})
	}
}

func TestMX16GentleKeysUseReadySetInSerialRaceAndCreative(t *testing.T) {
	const id = 91763
	for _, mode := range []string{dbmodel.CircuitModeDirect, dbmodel.CircuitModeGentle, dbmodel.CircuitModeStandard} {
		ch := dbmodel.Channel{ID: id, Enabled: true, CircuitMode: mode, Keys: []dbmodel.ChannelKey{
			{ID: 1, Enabled: true, ChannelKey: "fixture-a", StatusCode: 503, LastUseTimeStamp: time.Now().Unix()},
			{ID: 2, Enabled: true, ChannelKey: "fixture-b"},
			{ID: 3, Enabled: false, ChannelKey: "fixture-off"},
			{ID: 4, Enabled: true},
		}}
		if err := ch.NormalizeCircuitProtection(); err != nil {
			t.Fatal(err)
		}
		serial := automaticChannelKeys(&ch)
		race := raceKeysForChannel(nil, dbmodel.GroupItem{}, &ch, "chat", "fixture", "", nil)
		creative := (&CreativeAttempt{}).selectKey(&ch, "fixture", ch.Keys)
		wantFirst, wantLen := 2, 1
		if mode == dbmodel.CircuitModeDirect {
			wantFirst, wantLen = 1, 2
		}
		for _, got := range [][]dbmodel.ChannelKey{serial, race} {
			if len(got) != wantLen || got[0].ID != wantFirst {
				t.Fatalf("%s returned unexpected keys: %+v", mode, got)
			}
		}
		if len(creative) != 1 || creative[0].ID != wantFirst {
			t.Fatalf("%s creative pin: %+v", mode, creative)
		}
	}
}

func TestMX16GentleRecoveryCombinesChannelRestAndKeyWait(t *testing.T) {
	const id = 91764
	t.Cleanup(func() { balancer.ResetChannel(id) })
	ch := dbmodel.Channel{ID: id, CircuitMode: dbmodel.CircuitModeGentle, Keys: []dbmodel.ChannelKey{
		{ID: 1, Enabled: true, ChannelKey: "fixture", StatusCode: 200},
	}}
	target := balancer.CircuitProbeTarget{ChannelID: id, KeyID: 1, Model: "fixture", Endpoint: "chat"}
	for range 3 {
		balancer.RecordProtectedFailure(target, 6, "fixture", 503, 0, 0, true, true, 120)
	}
	item := dbmodel.GroupItem{ChannelID: id, ModelName: "fixture"}
	if d := planMemberRecoveryWait(&ch, item, "chat", nil); d < 10*time.Second || d > 15*time.Second {
		t.Fatalf("expected the first 15s gentle outage rest; got %s", d)
	}
	ch.Keys[0].StatusCode, ch.Keys[0].LastUseTimeStamp = 401, time.Now().Unix()
	if d := planMemberRecoveryWait(&ch, item, "chat", nil); d < 14*time.Minute {
		t.Fatalf("gentle rest shortened an independent auth quarantine: %s", d)
	}
}
