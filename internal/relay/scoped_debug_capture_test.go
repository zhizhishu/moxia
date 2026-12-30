package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func TestScopedDebugCaptureRequiresPositiveExplicitID(t *testing.T) {
	setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyLogMode, dbmodel.LogModeNormal); err != nil {
		t.Fatalf("set normal log mode: %v", err)
	}
	op.LogModeOnSettingChanged(dbmodel.SettingKeyLogMode)
	levelBefore := log.GetLevel()

	for _, bad := range []int{0, -1, -99} {
		disable, err := enableScopedDebugCapture(bad)
		if err == nil || disable != nil {
			t.Fatalf("enable scoped capture(%d): disable returned=%t, err=%v, want error", bad, disable != nil, err)
		}
		if scopedDebugCaptureActive(bad) {
			t.Fatalf("invalid api key id %d must never be active", bad)
		}
	}

	disable, err := enableScopedDebugCapture(42)
	if err != nil {
		t.Fatalf("enable scoped capture(42): %v", err)
	}
	t.Cleanup(disable)
	if !scopedDebugCaptureActive(42) {
		t.Fatal("explicit positive id must be active")
	}
	for _, other := range []int{0, 7, 41, 43, -42} {
		if scopedDebugCaptureActive(other) {
			t.Fatalf("only the explicit id may be active, got %d", other)
		}
	}
	if op.LogModeDebugActive() {
		t.Fatal("scoped capture must not turn on global log_mode=debug")
	}
	if mode, err := op.SettingGetString(dbmodel.SettingKeyLogMode); err != nil || mode != dbmodel.LogModeNormal {
		t.Fatalf("scoped capture changed persisted log_mode: %q err=%v", mode, err)
	}
	if log.GetLevel() != levelBefore {
		t.Fatalf("scoped capture changed runtime log level: %q -> %q", levelBefore, log.GetLevel())
	}

	inbound := http.Header{
		"Authorization":     {"Bearer scoped-inbound-secret-123"},
		"Cookie":            {"session=scoped-cookie-secret"},
		"Anthropic-Version": {"2023-06-01"},
		"X-Unknown":         {"user-private-value"},
	}
	enabled := NewRelayMetrics(42, 1, "", "m", nil)
	enabled.enableDebugCapture(inbound)
	if enabled.debug == nil || !enabled.debug.scoped {
		t.Fatal("enabled api key id must attach the scoped safe recorder")
	}
	info := enabled.buildDebugInfo(time.Second)
	if info == nil {
		t.Fatal("enabled scoped capture must build safe info")
	}
	raw, _ := json.Marshal(info)
	for _, secret := range []string{"scoped-inbound-secret-123", "scoped-cookie-secret", "user-private-value"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("scoped inbound projection leaked %q: %s", secret, raw)
		}
	}
	for _, h := range info.InboundHeaders {
		if scopedSensitiveHeader(h.Name) {
			t.Fatalf("scoped inbound must not store credential header %q", h.Name)
		}
	}

	other := NewRelayMetrics(7, 1, "", "m", nil)
	other.enableDebugCapture(inbound)
	if other.debug == nil || !other.debug.failuresOnly || other.debug.scoped {
		t.Fatal("another api key id must not enable scoped or global debug")
	}
	zero := NewRelayMetrics(0, 1, "", "m", nil)
	zero.enableDebugCapture(inbound)
	if zero.debug == nil || !zero.debug.failuresOnly || zero.debug.scoped {
		t.Fatal("zero api key id must not enable scoped or global debug")
	}

	rawMetrics := newRawProtocolRelayMetrics(42, 1, "", "m", "responses", "/v1/responses")
	ctx := rawMetrics.enableDebugCapture(context.Background(), inbound)
	if rawMetrics.debug == nil || debugRecorderFrom(ctx) != rawMetrics.debug {
		t.Fatal("raw protocol metrics must attach the scoped recorder")
	}
	rawOther := newRawProtocolRelayMetrics(0, 1, "", "m", "responses", "/v1/responses")
	rawOther.enableDebugCapture(context.Background(), inbound)
	if rawOther.debug == nil || !rawOther.debug.failuresOnly || rawOther.debug.scoped {
		t.Fatal("raw protocol zero id must not enable scoped or global debug")
	}
	imgMetrics := newImagesRelayMetrics(42, 1, "", "img", "images_generations", "/v1/images/generations")
	imgMetrics.enableDebugCapture(context.Background(), inbound)
	if imgMetrics.debug == nil {
		t.Fatal("images metrics must attach the scoped recorder")
	}

	disable()
	disable()
	if scopedDebugCaptureActive(42) {
		t.Fatal("disable must remove the explicit id")
	}
	afterDisable := NewRelayMetrics(42, 1, "", "m", nil)
	afterDisable.enableDebugCapture(inbound)
	if afterDisable.debug == nil || !afterDisable.debug.failuresOnly || afterDisable.debug.scoped {
		t.Fatal("disabled scoped capture must return to failure-only observation")
	}
}

func TestScopedDebugCaptureRejectsPrefixHeadersAndMalformedShapes(t *testing.T) {
	inbound := http.Header{}
	inbound.Set("X-Codex-Evil", "private-codex-prefix")
	inbound.Set("X-Stainless-Evil", "private-stainless-prefix")
	inbound.Set("X-Codex-Turn-Metadata", "not-json")
	inbound.Set("Anthropic-Version", "2023-06-01-extra")
	inbound.Set("X-Stainless-Timeout", "12ms")
	inbound.Set("X-Request-Id", "bad value")
	inbound.Set("Retry-After", "tomorrow")
	inbound.Set("Content-Type", "application/json; charset=utf-8")
	inbound.Set("X-Codex-Beta-Features", "remote_compaction_v2")
	inbound.Set("X-Codex-Window-Id", "probe-session:0")
	inbound.Set("X-Openai-Internal-Codex-Responses-Lite", "true")
	inbound.Set("Date", "Wed, 21 Oct 2015 07:28:00 GMT")
	projected := scopedHeaderProjection(inbound, nil, true)
	got := map[string]string{}
	for _, h := range projected {
		got[h.Name] = h.Value
	}
	for _, name := range []string{
		"X-Codex-Evil", "X-Stainless-Evil", "X-Codex-Turn-Metadata",
		"Anthropic-Version", "X-Stainless-Timeout", "X-Request-Id", "Retry-After",
	} {
		if got[name] != dbmodel.RelayLogDebugHeaderHiddenTag {
			t.Fatalf("%s must be hidden for prefix/malformed shape, got %q", name, got[name])
		}
	}
	if got["Content-Type"] != "application/json; charset=utf-8" ||
		got["X-Codex-Beta-Features"] != "remote_compaction_v2" ||
		got["X-Codex-Window-Id"] != "probe-session:0" ||
		got["X-Openai-Internal-Codex-Responses-Lite"] != "true" ||
		got["Date"] != "Wed, 21 Oct 2015 07:28:00 GMT" {
		t.Fatalf("valid exact-allowlist headers lost: %#v", got)
	}
}

func TestScopedDebugCaptureTightensProtocolHeaderShapes(t *testing.T) {
	valid := map[string]string{
		"Accept":                                 "application/json, */*;q=0.8",
		"Accept-Encoding":                        "gzip, deflate, br, zstd",
		"Accept-Language":                        "zh-CN,zh;q=0.9,en;q=0.8",
		"Cache-Control":                          "max-age=0, no-cache",
		"Connection":                             "keep-alive",
		"Content-Encoding":                       "gzip",
		"Transfer-Encoding":                      "chunked",
		"Server":                                 "nginx/1.25.3 (Ubuntu)",
		"User-Agent":                             "codex_cli_rs/0.42.0 (Ubuntu; x86_64)",
		"Anthropic-Beta":                         "remote_compaction_v2, delta.sequence_number",
		"X-Codex-Turn-Metadata":                  `{"turn_id":"turn-1","session_id":"sess-1","timestamp":1700000000000}`,
		"X-Openai-Internal-Codex-Responses-Lite": "true",
	}
	invalid := map[string]string{
		"Accept":                                 "secret sentence with spaces",
		"Accept-Encoding":                        "gzip;q=abc",
		"Accept-Language":                        "not a language!",
		"Cache-Control":                          "max-age=0, echo secret",
		"Connection":                             "keep-alive, bad text",
		"Content-Encoding":                       "gzip, evil text",
		"Transfer-Encoding":                      "chunked, bad text",
		"Server":                                 "secret@text",
		"User-Agent":                             strings.Repeat("a", 300),
		"Anthropic-Beta":                         "beta with spaces",
		"X-Codex-Turn-Metadata":                  `{"note":"private user text"}`,
		"X-Openai-Internal-Codex-Responses-Lite": "yes",
	}
	inbound := http.Header{}
	for name, value := range valid {
		inbound.Set(name, value)
	}
	projected := scopedHeaderProjection(inbound, nil, true)
	got := map[string]string{}
	for _, h := range projected {
		got[h.Name] = h.Value
	}
	for name, value := range valid {
		if got[name] != value {
			t.Fatalf("valid %s = %q, want %q", name, got[name], value)
		}
	}

	inbound = http.Header{}
	for name, value := range invalid {
		inbound.Set(name, value)
	}
	projected = scopedHeaderProjection(inbound, nil, true)
	got = map[string]string{}
	for _, h := range projected {
		got[h.Name] = h.Value
	}
	for name := range invalid {
		if got[name] != dbmodel.RelayLogDebugHeaderHiddenTag {
			t.Fatalf("malformed/oversized %s must be hidden, got %q", name, got[name])
		}
	}

	for name, value := range map[string]string{
		"X-Codex-Turn-Metadata": `{"turn_id":"bad value"}`,
		"User-Agent":            `bad"quote`,
		"Accept":                strings.Repeat("a/", 200) + "b",
	} {
		if got := scopedHeaderValue(name, []string{value}, nil); got != dbmodel.RelayLogDebugHeaderHiddenTag {
			t.Fatalf("malformed %s must be hidden, got %q", name, got)
		}
	}
	for _, value := range []string{
		`{"turn_id":{"nested":"x"}}`,
		`{"turn_id":"turn-1","timestamp":1234567890123456789012345}`,
		`{"turn_id":"turn-1","extra":"secret"}`,
		`{"turn_id":"turn-1","turn_id":"turn-2"}`,
		`{"turn_id":"bad value","turn_id":"turn-1"}`,
	} {
		if got := scopedHeaderValue("X-Codex-Turn-Metadata", []string{value}, nil); got != dbmodel.RelayLogDebugHeaderHiddenTag {
			t.Fatalf("malformed turn metadata must be hidden: %s -> %q", value, got)
		}
	}
	if got := scopedHeaderValue("X-Codex-Turn-Metadata", []string{`{"originator":"codex_app_server"}`}, nil); got != `{"originator":"codex_app_server"}` {
		t.Fatalf("valid compact turn metadata lost: %q", got)
	}
}

func TestScopedDebugCaptureCollapsesCaseDuplicateHeaderKeys(t *testing.T) {
	inbound := http.Header{
		"Anthropic-Version": {"2023-06-01"},
		"anthropic-version": {"2023-06-01"},
		"X-Dup":             {"alpha"},
		"x-dup":             {"beta"},
		"Authorization":     {"Bearer inbound-secret-one"},
		"aUtHoRiZaTiOn":     {"Bearer inbound-secret-two"},
	}
	projected := scopedHeaderProjection(inbound, nil, true)
	seen := map[string]int{}
	for _, h := range projected {
		key := strings.ToLower(h.Name)
		seen[key]++
		if scopedSensitiveHeader(h.Name) {
			t.Fatalf("sensitive inbound duplicate stored: %+v", h)
		}
	}
	if seen["anthropic-version"] != 1 || seen["x-dup"] != 1 || len(projected) != 2 {
		t.Fatalf("case-duplicate inbound headers persisted more than once: %+v", projected)
	}

	outbound := scopedHeaderProjection(http.Header{
		"Authorization": {"Bearer outbound-secret-one"},
		"authorization": {"Bearer outbound-secret-two"},
	}, nil, false)
	if len(outbound) != 1 || outbound[0].Value != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("case-duplicate outbound credential must collapse to one hidden record: %+v", outbound)
	}
}

func TestScopedDebugCaptureProjectsSafeProtocolAndTiming(t *testing.T) {
	const (
		inboundAuth     = "Bearer sk-moxia-inbound-secret-abcdef0123456789"
		inboundToken    = "sk-moxia-inbound-secret-abcdef0123456789"
		inboundCookie   = "session=cookie-secret-value-42"
		inboundAlias    = "alias-secret-value-77"
		googleAlias     = "google-alias-secret-88"
		mjAlias         = "mj-alias-secret-99"
		channelKey      = "sk-channel-secret-0123456789abcdef"
		issuedCookie    = "upstream-session=issued-cookie-secret"
		issuedCookieVal = "issued-cookie-secret"
		issuedToken     = "issued-credential-token-value"
	)

	inbound := http.Header{
		"Authorization":       {inboundAuth},
		"aUtHoRiZaTiOn":       {"Bearer " + inboundToken},
		"Cookie":              {inboundCookie},
		"x-api-key":           {inboundAlias},
		"X-Goog-Api-Key":      {googleAlias},
		"MJ-API-SECRET":       {mjAlias},
		"X-Auth-Token":        {inboundAlias},
		"Anthropic-Version":   {"2023-06-01"},
		"User-Agent":          {"debug-test-client/1.0"},
		"Anthropic-Beta":      {"beta-normal", "echo " + inboundAlias},
		"X-Long":              {strings.Repeat("x", 4096)},
		"X-Stainless-Timeout": {strings.Repeat("1", 4096)},
		"X-Unknown":           {"private " + inboundAlias},
	}
	inboundBefore := inbound.Clone()

	start := time.Now().Add(-time.Second)
	d := newScopedDebugRecorder(start, inbound)
	if !reflect.DeepEqual(inboundBefore, inbound) {
		t.Fatal("scoped recorder construction mutated inbound headers")
	}

	channel := &dbmodel.Channel{
		ID:   11,
		Name: "private-channel-name",
		Keys: []dbmodel.ChannelKey{{ChannelKey: channelKey}},
	}
	d.target(channel, 7, channelKey)
	d.route("primary", dbmodel.Group{ID: 5, Name: "private-group", Mode: dbmodel.GroupModeFillFirst}, nil, true)
	call := d.beginTarget()

	reqURL, err := url.Parse("http://user:pass@upstream.example:8443/v1/chat/completions?key=" + channelKey + "&foo=bar#frag")
	if err != nil {
		t.Fatal(err)
	}
	req := &http.Request{
		Method: http.MethodPost,
		URL:    reqURL,
		Header: http.Header{
			"Authorization":      {"Bearer " + channelKey},
			"x-api-key":          {"dup-channel-1", "dup-channel-2"},
			"Content-Type":       {"application/json"},
			"User-Agent":         {"codex_cli_rs/0.42.0"},
			"Anthropic-Beta":     {"normal-beta", "echo " + inboundAlias},
			"X-Custom":           {"echo " + channelKey},
			"X-Long":             {strings.Repeat("y", 4096)},
			"X-Unknown-Protocol": {"private " + inboundCookie},
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Header: http.Header{
			"Content-Type":   {"application/json"},
			"Cache-Control":  {"max-age=0", "echo " + issuedCookieVal},
			"Set-Cookie":     {issuedCookie + "; Path=/; HttpOnly"},
			"X-Cookie-Echo":  {"prefix " + issuedCookieVal},
			"X-Issued-Token": {issuedToken},
			"Anthropic-Beta": {"ok", "echo " + channelKey},
			"Date":           {"Wed, 21 Oct 2015 07:28:00 GMT"},
			"X-Unknown-Resp": {"private " + inboundAlias},
		},
	}
	reqBefore := req.Header.Clone()
	respBefore := resp.Header.Clone()

	call.end(req, resp, nil)
	rawBody := "rejected " + inboundToken + " " + channelKey + " " + issuedCookieVal
	call.errorBody([]byte(rawBody))
	call.note("must not be persisted in scoped mode")
	if !reflect.DeepEqual(reqBefore, req.Header) || !reflect.DeepEqual(respBefore, resp.Header) {
		t.Fatal("scoped observation mutated live request/response headers")
	}

	info := d.build(2*time.Second, start.Add(500*time.Millisecond))
	if info == nil || len(info.Calls) != 1 {
		t.Fatalf("missing scoped debug call: %+v", info)
	}
	got := info.Calls[0]
	if got.ChannelID != 11 || got.ChannelKeyID != 7 || got.ChannelName != "" {
		t.Fatalf("call identity projection wrong: %+v", got)
	}
	if got.Method != http.MethodPost || got.Status != http.StatusServiceUnavailable {
		t.Fatalf("method/status not captured: %+v", got)
	}
	if got.URL != "http://upstream.example:8443/v1/chat/completions" {
		t.Fatalf("URL must drop userinfo/query/fragment, got %q", got.URL)
	}
	if got.Error != "" || len(got.Notes) != 0 {
		t.Fatal("scoped mode must not store transport error text or notes")
	}
	if got.ErrorBody != rawBody || got.ErrorBodyState != "complete" {
		t.Fatal("scoped mode changed the authorized HTTP failure document")
	}
	row := dbmodel.RelayLog{DebugInfo: info}
	if op.RelayLogRedact(row).DebugInfo != nil || op.RelayLogOmitContent(row).DebugInfo != nil {
		t.Fatal("scoped error document escaped the administrator detail boundary")
	}
	if info.Timing.TotalMs != 2000 || info.Timing.FirstTokenMs != 500 || info.Timing.GenerationMs != 1500 {
		t.Fatalf("timing projection wrong: %+v", info.Timing)
	}
	if info.Timing.UpstreamCalls != 1 || got.StartMs < 0 || got.HeaderMs < 0 {
		t.Fatalf("call timing missing: %+v", info.Timing)
	}
	if len(info.Routes) != 1 || info.Routes[0].GroupID != 5 || info.Routes[0].GroupName != "" ||
		info.Routes[0].Mode != "fill_first" || info.Routes[0].Trace != "" {
		t.Fatalf("route projection wrong: %+v", info.Routes)
	}

	for _, h := range info.InboundHeaders {
		if scopedSensitiveHeader(h.Name) {
			t.Fatalf("inbound credential header persisted: %+v", h)
		}
	}
	inboundByName := map[string]string{}
	for _, h := range info.InboundHeaders {
		inboundByName[h.Name] = h.Value
	}
	if inboundByName["Anthropic-Version"] != "2023-06-01" || inboundByName["User-Agent"] != "debug-test-client/1.0" {
		t.Fatalf("protocol inbound headers lost: %+v", inboundByName)
	}
	if inboundByName["Anthropic-Beta"] != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("duplicate inbound echo must be hidden: %q", inboundByName["Anthropic-Beta"])
	}
	if inboundByName["X-Long"] != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("unknown inbound header must not keep value: %q", inboundByName["X-Long"])
	}
	if len(inboundByName["X-Stainless-Timeout"]) != dbmodel.RelayLogDebugMaxHeaderValue {
		t.Fatalf("overlong protocol header must be capped before storage: %d", len(inboundByName["X-Stainless-Timeout"]))
	}

	reqHeaders := map[string]string{}
	for _, h := range got.RequestHeaders {
		reqHeaders[h.Name] = h.Value
	}
	if reqHeaders["Content-Type"] != "application/json" || reqHeaders["User-Agent"] != "codex_cli_rs/0.42.0" {
		t.Fatalf("safe outbound protocol headers lost: %+v", reqHeaders)
	}
	if reqHeaders["Authorization"] != dbmodel.RelayLogDebugHeaderHiddenTag || reqHeaders["x-api-key"] != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("outbound credential aliases must be hidden: %+v", reqHeaders)
	}
	if reqHeaders["Anthropic-Beta"] != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("duplicate outbound echo must be hidden: %q", reqHeaders["Anthropic-Beta"])
	}
	if reqHeaders["X-Long"] != dbmodel.RelayLogDebugHeaderHiddenTag || reqHeaders["X-Custom"] != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("unknown/long outbound headers must not keep values: %+v", reqHeaders)
	}

	respHeaders := map[string]string{}
	for _, h := range got.ResponseHeaders {
		respHeaders[h.Name] = h.Value
	}
	if respHeaders["Content-Type"] != "application/json" || respHeaders["Date"] != "Wed, 21 Oct 2015 07:28:00 GMT" {
		t.Fatalf("safe response protocol headers lost: %+v", respHeaders)
	}
	if respHeaders["Set-Cookie"] != dbmodel.RelayLogDebugHeaderHiddenTag || respHeaders["X-Issued-Token"] != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("issued credentials must be hidden: %+v", respHeaders)
	}
	if respHeaders["Cache-Control"] != dbmodel.RelayLogDebugHeaderHiddenTag || respHeaders["Anthropic-Beta"] != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("response echoed secrets must be hidden: %+v", respHeaders)
	}
	if respHeaders["X-Cookie-Echo"] != dbmodel.RelayLogDebugHeaderHiddenTag || respHeaders["X-Unknown-Resp"] != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("response aliases/unknown headers must not keep values: %+v", respHeaders)
	}

	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		inboundAuth, inboundToken, inboundCookie, inboundAlias, googleAlias, mjAlias,
		channelKey, issuedCookie, issuedCookieVal, issuedToken,
		"private-channel-name", "private-group", "user:pass", "foo=bar", "dup-channel-1", "dup-channel-2",
	} {
		// Only the exact, separately asserted upstream document may contain its
		// synthetic echoes. No extra occurrence in any protocol field is allowed.
		if strings.Count(string(raw), secret) != strings.Count(rawBody, secret) {
			t.Fatal("scoped protocol metadata leaked a credential or private field")
		}
	}
	if len(raw) > dbmodel.RelayLogDebugMaxTotalBytes {
		t.Fatalf("scoped debug info exceeds cap: %d", len(raw))
	}
}

func TestDiagnosticDebugJSONDedupesHeaderKeys(t *testing.T) {
	regular := debugHeaders(http.Header{
		"Anthropic-Version": {"2023-06-01"},
		"anthropic-version": {"2023-06-01"},
		"X-Dup":             {"alpha"},
		"x-dup":             {"beta"},
	})
	seen := map[string]int{}
	for _, h := range regular {
		seen[strings.ToLower(h.Name)]++
	}
	if len(regular) != 2 || seen["anthropic-version"] != 1 || seen["x-dup"] != 1 {
		t.Fatalf("regular debug headers kept duplicate keys: %+v", regular)
	}
	if regular[1].Name != "X-Dup" || regular[1].Value != "alpha, beta" {
		t.Fatalf("regular debug merged header drifted: %+v", regular)
	}

	row := dbmodel.RelayLog{
		DebugInfo: &dbmodel.RelayLogDebugInfo{
			InboundHeaders: []dbmodel.RelayLogDebugHeader{
				{Name: "X-Inbound", Value: "one"},
				{Name: "x-inbound", Value: "two"},
			},
			Calls: []dbmodel.RelayLogDebugCall{{
				ChannelID: 1,
				RequestHeaders: []dbmodel.RelayLogDebugHeader{
					{Name: "Authorization", Value: "Bearer first"},
					{Name: "authorization", Value: "Bearer second"},
					{Name: "X-Dup", Value: "alpha"},
					{Name: "x-dup", Value: "beta"},
				},
				ResponseHeaders: []dbmodel.RelayLogDebugHeader{
					{Name: "Set-Cookie", Value: "a=1"},
					{Name: "set-cookie", Value: "b=2"},
				},
			}},
		},
	}
	op.ProjectOperatorLogContent(&row)
	if row.DebugInfo == nil {
		t.Fatal("operator projection dropped debug info")
	}
	if got := row.DebugInfo.InboundHeaders; len(got) != 1 || got[0].Name != "X-Inbound" || got[0].Value != "one, two" {
		t.Fatalf("operator inbound debug headers kept duplicate keys: %+v", got)
	}
	req := row.DebugInfo.Calls[0].RequestHeaders
	if len(req) != 2 || req[0].Name != "Authorization" || req[0].Value != dbmodel.RelayLogDebugHeaderHiddenTag ||
		req[1].Name != "X-Dup" || req[1].Value != "alpha, beta" {
		t.Fatalf("operator request debug headers kept duplicate keys: %+v", req)
	}
	respHeaders := row.DebugInfo.Calls[0].ResponseHeaders
	if len(respHeaders) != 1 || respHeaders[0].Value != dbmodel.RelayLogDebugHeaderHiddenTag {
		t.Fatalf("operator response debug headers kept duplicate keys: %+v", respHeaders)
	}
	raw, err := json.Marshal(row.DebugInfo)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), `"name":"X-Dup"`) != 1 || strings.Count(string(raw), `"name":"X-Inbound"`) != 1 {
		t.Fatalf("serialized diagnostic JSON still carries duplicate header keys: %s", raw)
	}
}
