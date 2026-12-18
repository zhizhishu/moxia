package relay

import (
	"context"
	"errors"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCreativePinFiltersCoolingAndChangedCredentials(t *testing.T) {
	var n int
	ctx, sc := NewCreativeAttempt(t.Context(), CreativeRoute{}, func(context.Context) (bool, error) { n++; return true, nil })
	ch := dbmodel.Channel{ID: 910011, Enabled: true, RaceMode: true, Keys: []dbmodel.ChannelKey{
		{ID: 1, Enabled: true, ChannelKey: "fixture-a", StatusCode: 429, LastUseTimeStamp: time.Now().Unix()},
		{ID: 2, Enabled: true, ChannelKey: "fixture-b"},
	}}
	view, err := sc.ChannelView(ch, "m")
	if err != nil || len(view.Keys) != 1 || view.Keys[0].ID != 2 || view.RaceMode || !ch.RaceMode || len(ch.Keys) != 2 {
		t.Fatal("isolated channel view not strict")
	}
	ra := &relayAttempt{channel: &view, usedKey: view.Keys[0], wireModel: "m"}
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://fixture.invalid/generate", strings.NewReader("{}"))
	if err := sc.admit(ra, req, http.DefaultClient); err != nil {
		t.Fatal(err)
	}
	if err := sc.admit(ra, req, http.DefaultClient); err == nil || n != 1 {
		t.Fatal("a fallback acquired a second permit")
	}
	pin := sc.Facts().Route
	_, again := NewCreativeAttempt(ctx, pin, func(context.Context) (bool, error) { t.Fatal("changed credential reached dispatch"); return false, nil })
	ra.usedKey.ChannelKey = "fixture-replaced"
	if err := again.admit(ra, req, http.DefaultClient); err == nil {
		t.Fatal("same ID accepted changed key")
	}
	ra.usedKey = view.Keys[0]
	req.URL.Path = "/changed"
	if err := again.admit(ra, req, http.DefaultClient); err == nil {
		t.Fatal("endpoint silently changed")
	}
	ch.Keys[1].Enabled = false
	if _, err := again.ChannelView(ch, "m"); err == nil {
		t.Fatal("pin changed to another key")
	}
	// Direct / cloaked / internal http channels remain admissible while preserving single-key isolation.
	chDirect := dbmodel.Channel{ID: 910012, Enabled: false, CircuitMode: dbmodel.CircuitModeDirect, Cloak: dbmodel.ChannelCloak{Mode: "auto", ProfileID: 1}, Keys: []dbmodel.ChannelKey{
		{ID: 5, Enabled: true, ChannelKey: "fixture-direct"},
	}}
	_, scDirect := NewCreativeAttempt(t.Context(), CreativeRoute{}, func(context.Context) (bool, error) { return true, nil })
	if dv, err := scDirect.ChannelView(chDirect, "m"); err != nil || len(dv.Keys) != 1 {
		t.Fatalf("direct/cloaked/disabled channel rejected: %v", err)
	}
}

func TestCreativeRedirectDoesNotReplayPOST(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.Header().Set("Location", "/again")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", srv.URL, strings.NewReader("{}"))
	_, sc := NewCreativeAttempt(t.Context(), CreativeRoute{}, nil)
	resp, err := sc.do(srv.Client(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 307 || count.Load() != 1 {
		t.Fatalf("redirect escaped, count=%d status=%d", count.Load(), resp.StatusCode)
	}
}

func TestCreativeRefusalEvidenceIsNotStatusOnly(t *testing.T) {
	const transient = `{"error":{"code":"rate_limit_exceeded"}}`
	for _, tc := range []struct {
		name                string
		status              int
		body                string
		committed, deny, ok bool
	}{
		{"structured temporary rejection", 429, transient, false, false, true},
		{"transient 502 bad gateway", 502, `{"error":{"message":"bad gateway"}}`, false, false, true},
		{"transient 503 overloaded", 503, `{"error":{"message":"overloaded"}}`, false, false, true},
		{"operator veto", 429, transient, false, true, false},
		{"already wrote output", 429, transient, true, false, false},
		{"unknown usage", 429, `{"error":{"code":"rate_limit_exceeded"},"usage":{"total_tokens":2}}`, false, false, false},
		{"quota", 429, `{"error":{"code":"insufficient_quota"}}`, false, false, false},
		{"gateway", 504, transient, false, false, false},
		{"plain rejection", 429, "later", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := &CreativeAttempt{facts: CreativeFacts{Sent: true}}
			d := errorjudge.Decision{Category: errorjudge.CategoryRateLimited, RuleID: "upstream.rate_limited", Retry: errorjudge.RetryNextChannel, Cooldown: 90 * time.Second}
			if tc.deny {
				d.Retry = errorjudge.RetryNone
			}
			sc.observe(d, newUpstreamError(tc.status, []byte(tc.body)), tc.committed)
			facts := sc.Facts()
			if (facts.Reason != "") != tc.ok || tc.ok && facts.Floor < 90*time.Second {
				t.Fatalf("wrong evidence %+v", facts)
			}
		})
	}
	sc := &CreativeAttempt{facts: CreativeFacts{Sent: true}}
	d := errorjudge.Decision{Category: errorjudge.CategoryUpstreamError, Retry: errorjudge.RetryNextChannel}
	sc.observe(d, io.ErrUnexpectedEOF, false)
	if sc.Facts().Reason != "" {
		t.Fatal("ambiguous EOF authorized")
	}
	sc.dialFailed = true
	sc.observe(d, errors.New("fixture"), false)
	if sc.Facts().Reason != "network_error" {
		t.Fatal("proven failed dial not admitted")
	}
}
