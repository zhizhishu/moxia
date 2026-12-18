package creative_audit

import (
	"context"
	"errors"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"testing"
	"time"
)

func TestCreativeRetryIntersectsHardCapsAndEvidence(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, tc := range []struct {
		name             string
		attempt          int
		floor, remaining time.Duration
		status, reason   string
		opt, partial, ok bool
	}{
		{"temporary typed refusal", 0, 5 * time.Second, time.Minute, model.CreativeFailed, "rate_limited", false, false, true},
		{"transient 502/503 refusal", 0, 12 * time.Second, time.Minute, model.CreativeFailed, "upstream_transient", false, false, true},
		{"retry after not clipped", 0, 90 * time.Second, time.Minute * 4, model.CreativeFailed, "rate_limited", false, false, false},
		{"no new budget on retry", 1, 5 * time.Second, time.Second * 19, model.CreativeFailed, "rate_limited", false, false, false},
		{"last retry", 1, 0, time.Minute, model.CreativeFailed, "network_error", false, false, true},
		{"never fourth attempt", 2, 0, time.Minute, model.CreativeFailed, "network_error", false, false, false},
		{"ambiguous 504", 0, 0, time.Minute, model.CreativeFailed, "", false, false, false},
		{"some response", 0, 0, time.Minute, model.CreativeFailed, "network_error", false, true, false},
		{"invalid default", 0, 0, time.Minute, model.CreativeInvalid, "invalid_output", false, true, false},
		{"authorized one redraw", 0, 0, time.Minute, model.CreativeInvalid, "invalid_output", true, true, true},
		{"no second redraw", 1, 0, time.Minute, model.CreativeInvalid, "invalid_output", true, true, false},
		{"cancel never retries", 0, 0, time.Minute, model.CreativeCanceled, "network_error", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := model.ModelAuditCreative{MaxRetries: 2, RetryCount: tc.attempt, AutoRetryInvalid: tc.opt}
			facts := relay.CreativeFacts{Route: relay.CreativeRoute{KeyID: 1}, Sent: true, Floor: tc.floor, Reason: tc.reason}
			out := op.CreativeOutcome{Status: tc.status, FinishReason: "stop", WaitReason: tc.reason}
			if tc.partial {
				out.Raw = "visible"
				out.OutputTokens = 7
			}
			next, _, ok := retryWhen(&row, facts, out, now, now.Add(tc.remaining))
			if ok != tc.ok || (ok && next.Sub(now) < tc.floor) {
				t.Fatalf("due %v permitted %v", next, ok)
			}
		})
	}
}

func TestCreativeTruncationAndPrivacy(t *testing.T) {
	const full = "<svg><path/></svg>"
	for _, tc := range []struct {
		name, raw, reason, status string
		hidden, cut               bool
	}{
		{"complete at length", full, "length", model.CreativeDone, false, false},
		{"complete draft followed by partial", full + "\n<svg><path", "length", model.CreativeInvalid, false, true},
		{"broken XML", "<svg><g></svg>", "length", model.CreativeInvalid, false, true},
		{"reasoning fallback", full, "stop", model.CreativeInvalid, true, false},
		{"policy terminal", full, "content_filter", model.CreativeFailed, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := creativeResponseOutcome(modelverify.Response{Content: tc.raw, ContentFromReasoning: tc.hidden, FinishReason: tc.reason}, nil, "high", nil, nil, time.Minute)
			if out.Status != tc.status || out.ArtifactTruncated != tc.cut || tc.hidden && (out.Raw != "" || out.Content != "") {
				t.Fatalf("unexpected outcome: %+v", out)
			}
		})
	}
}

func TestLateCancelDoesNotInterruptRedraw(t *testing.T) {
	setupCreativeDB(t)
	row := model.ModelAuditCreative{RoundID: "one", Status: model.CreativeRunning, Generation: 2, Model: "m"}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	s := testService()
	old, dropOld := s.register(t.Context(), workID{row.ID, 1}, "one")
	current, drop := s.register(t.Context(), workID{row.ID, 2}, "one")
	defer drop()
	dropOld()
	if !errors.Is(old.Err(), context.Canceled) {
		t.Fatal("old handle still active")
	}
	s.CancelItem(row.ID)
	if current.Err() != nil {
		t.Fatal("stale signal canceled new generation")
	}
	if err := db.GetDB().Model(&row).Update("stop_requested", true).Error; err != nil {
		t.Fatal(err)
	}
	s.CancelRound("one")
	if !errors.Is(context.Cause(current), errCreativeCanceled) {
		t.Fatal("durable stop not observed")
	}
}

func TestLostRouteWitnessNeverRebinds(t *testing.T) {
	now := time.Now()
	s := testService()
	k := workID{7, 2}
	r := savedRoute{relay.CreativeRoute{KeyID: 9}, now.Add(time.Minute)}
	s.retainRoute(k, r)
	if _, ok := s.retryRoute(workID{7, 3}, now); ok {
		t.Fatal("pin crossed generation")
	}
	if _, ok := testService().retryRoute(k, now); ok {
		t.Fatal("new service inferred a route")
	}
	if _, ok := s.retryRoute(k, now.Add(time.Minute)); ok {
		t.Fatal("expired route reused")
	}
}

func TestBusySlotDefersWithoutDispatchOrRetryCharge(t *testing.T) {
	setupCreativeDB(t)
	ch := model.Channel{Name: "busy-fixture", Enabled: true, Model: "m", BaseUrls: []model.BaseUrl{{URL: "https://unused.invalid"}}, Keys: []model.ChannelKey{{ChannelKey: "fixture-only", Enabled: true}}}
	if err := op.ChannelCreate(&ch, t.Context()); err != nil {
		t.Fatal(err)
	}
	row := model.ModelAuditCreative{RoundID: "busy", Model: "m", ChannelID: ch.ID, Status: model.CreativePending}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	claimed, err := op.ModelAuditCreativeClaimNext(t.Context())
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v", err)
	}
	calls := 0
	s := New(func(int, string) (func(), bool) { calls++; return nil, false })
	s.ExecuteClaimed(t.Context(), claimed)
	var got model.ModelAuditCreative
	if err := db.GetDB().First(&got, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if calls != 1 || got.Status != model.CreativePending || got.RetryCount != 0 || got.NextRetryAt == nil || string(got.WaitReason) != "slot_busy" || got.DispatchPhase != "" {
		t.Fatalf("unexpected deferral: %+v", got)
	}
}
