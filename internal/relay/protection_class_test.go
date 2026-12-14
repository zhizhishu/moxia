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
