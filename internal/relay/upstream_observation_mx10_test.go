package relay

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

func TestMX10UpstreamObservationHasAttemptIdentity(t *testing.T) {
	const (
		key    = "opaque-selected-fixture"
		custom = "opaque-independent-fixture"
		cookie = "opaque-session-fixture"
		wire   = "opaque-wire-fixture"
	)
	ch := &dbmodel.Channel{CustomHeader: []dbmodel.CustomHeader{{HeaderKey: "Ocp-Apim-Subscription-Key", HeaderValue: custom}}}
	d := &debugRecorder{start: time.Now(), inbound: debugHeaders(http.Header{"X-User-Prompt": {key}})}
	m := &imagesRelayMetrics{debug: d}
	m.targetUpstream(ch, 7, key)
	c := d.beginTarget()
	// Starting a subsequent serial attempt cannot change the first call's snapshot.
	m.targetUpstream(&dbmodel.Channel{}, 8, "different-fixture")
	req := &http.Request{Header: http.Header{"Authorization": {"Bearer " + wire}, "Ocp-Apim-Subscription-Key": {custom}}}
	res := &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{
		"Set-Cookie":   {"unexpected-name=" + cookie + "; HttpOnly; Secure"},
		"X-Cookie":     {"prefix:" + cookie},
		"X-Wire-Echo":  {"prefix:" + wire},
		"X-Boundary":   {"ordinary", strings.Repeat("z", dbmodel.RelayLogDebugMaxHeaderValue-2) + key},
		"X-Custom":     {"echo " + custom},
		"Content-Type": {"application/json"},
	}}
	reqBefore, resBefore := req.Header.Clone(), res.Header.Clone()
	c.end(req, res, nil)
	c.errorBody([]byte("rejected " + strings.Join([]string{key, custom, cookie, wire}, " ")))
	info := d.build(time.Second, time.Time{})
	if info == nil || len(info.Calls) != 1 || len(info.InboundHeaders) != 1 || info.InboundHeaders[0].Value != key {
		t.Fatal("lost call or changed inbound content")
	}
	call := info.Calls[0]
	if call.ChannelKeyID != 7 || !strings.Contains(call.ErrorBody, "rejected") || len(call.ResponseHeaders) != len(res.Header) {
		t.Fatal("missing or misattributed observation")
	}
	for _, h := range call.ResponseHeaders {
		want := dbmodel.RelayLogDebugHeaderHiddenTag
		if h.Name == "Content-Type" {
			want = "application/json"
		}
		if h.Value != want {
			t.Errorf("incorrect projection for %s", h.Name)
		}
	}
	for _, s := range []string{key, custom, cookie, wire} {
		if !strings.Contains(call.ErrorBody, s) {
			t.Fatalf("admin error body lost fixture credential %q: %q", s, call.ErrorBody)
		}
	}
	_, _, _, msg := relayErrorResponseFor(newUpstreamError(http.StatusUnauthorized, []byte(call.ErrorBody)), clientErrorScope{})
	for _, s := range []string{key, custom, cookie, wire} {
		if strings.Contains(msg, s) {
			t.Fatalf("downstream error leaked fixture credential %q: %q", s, msg)
		}
	}
	if !reflect.DeepEqual(reqBefore, req.Header) || !reflect.DeepEqual(resBefore, res.Header) {
		t.Fatal("observation mutated the wire")
	}
}

func TestMX10AuditBeforeWhitespaceAndLengthLimit(t *testing.T) {
	ch := &dbmodel.Channel{CustomHeader: []dbmodel.CustomHeader{{HeaderKey: "X-Subscription", HeaderValue: "fixture  with space"}}}
	secrets := attemptAuditSecrets(ch, "xy")
	raw := strings.Repeat("p", 395) + " fixture  with space xy"
	got := upstreamBodySummary(raw, secrets...)
	if strings.Contains(got, "fix") {
		t.Fatal("a credential was truncated before masking")
	}
	raw = "reject fixture  with space xy"
	up := newUpstreamError(401, []byte(raw))
	for _, msg := range []string{auditErrorMessage(up, secrets...), loggedFailureMessage(errors.New(raw), secrets)} {
		if !strings.Contains(msg, "reject") || strings.Contains(msg, "fixture") || strings.Contains(msg, "xy") {
			t.Fatal("audit projection lost the reason or kept a channel credential")
		}
	}
}
