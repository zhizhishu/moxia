package relay

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const (
	transparentProbeUA  = "codex_app_server/0.180.0 (Ubuntu 24.04.1; x86_64) unknown (codex_app_server; 0.180.0)"
	transparentProbeOrg = "codex_app_server"
)

func setTransparentProbeInboundHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", transparentProbeUA)
	req.Header.Set("Originator", transparentProbeOrg)
	req.Header.Set("Version", "0.180.0")
	req.Header.Set("Session-Id", "probe-session")
	req.Header.Set("X-Client-Request-Id", "probe-request")
	req.Header.Set("Thread-Id", "probe-thread")
	req.Header.Set("X-Codex-Beta-Features", "remote_compaction_v2")
	req.Header.Set("X-Codex-Turn-Metadata", `{"originator":"codex_app_server"}`)
	req.Header.Set("X-Codex-Window-Id", "probe-session:0")
	req.Header.Set("X-Codex-Exclude", "tools")
	req.Header.Set("X-Codex-Exclude-Stream-Fields", "delta.sequence_number")
	req.Header.Set("X-Openai-Internal-Codex-Responses-Lite", "true")
	req.Header.Set("X-Custom-Business", "keep-me")

	req.Header.Set("Authorization", "Bearer client-secret")
	req.Header.Set("X-Api-Key", "client-api-key")
	req.Header.Set("X-Goog-Api-Key", "client-google-key")
	req.Header.Set("Cookie", "admin_session=client-secret")
	req.Header.Set("X-Admin-Auth", "client-admin-secret")
	req.Header.Set("X-Moxia-Plan", "client-plan")
	req.Header.Set("X-Octopus-Plan", "legacy-plan")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	req.Header.Set("Forwarded", "for=203.0.113.9")
	req.Header.Set("Via", "1.1 client-proxy")
	req.Header.Set("CF-Ray", "client-ray")
	req.Header.Set("X-JA3", "client-ja3")
	req.Header.Set("Origin", "https://client.example")
	req.Header.Set("X-Title", "client-title")
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("Keep-Alive", "timeout=5")
	req.Header.Set("Proxy-Authorization", "Basic client-proxy-secret")
	req.Header.Set("TE", "trailers")
	req.Header.Set("Trailer", "X-Trailer")
	req.Header.Set("Transfer-Encoding", "chunked")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
}

func assertTransparentProbeHeaders(t *testing.T, h http.Header, wantUA, wantOriginator string) {
	t.Helper()
	if got := h.Get("User-Agent"); got != wantUA {
		t.Fatalf("User-Agent = %q, want %q", got, wantUA)
	}
	if got := h.Get("Originator"); got != wantOriginator {
		t.Fatalf("Originator = %q, want %q", got, wantOriginator)
	}
	for name, want := range map[string]string{
		"Version":                                "0.180.0",
		"Session-Id":                             "probe-session",
		"X-Client-Request-Id":                    "probe-request",
		"Thread-Id":                              "probe-thread",
		"X-Codex-Beta-Features":                  "remote_compaction_v2",
		"X-Codex-Turn-Metadata":                  `{"originator":"codex_app_server"}`,
		"X-Codex-Window-Id":                      "probe-session:0",
		"X-Codex-Exclude":                        "tools",
		"X-Codex-Exclude-Stream-Fields":          "delta.sequence_number",
		"X-Openai-Internal-Codex-Responses-Lite": "true",
		"X-Custom-Business":                      "keep-me",
	} {
		if got := h.Get(name); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{
		"X-Api-Key", "X-Goog-Api-Key", "Cookie", "X-Admin-Auth",
		"X-Moxia-Plan", "X-Octopus-Plan", "X-Forwarded-For", "X-Real-IP", "Forwarded",
		"Via", "CF-Ray", "X-JA3", "Origin", "X-Title", "Connection", "Keep-Alive",
		"Proxy-Authorization", "TE", "Trailer", "Transfer-Encoding", "Upgrade",
	} {
		if _, ok := h[http.CanonicalHeaderKey(name)]; ok {
			t.Fatalf("%s must not be forwarded upstream, got %q", name, h.Get(name))
		}
	}
}

func TestTransparentResponsesHeaderForwardingPreservesClientPairAndBusinessHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Host = "gateway.example"
	setTransparentProbeInboundHeaders(c.Request)

	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "transparent"},
	}
	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
	upstreamReq.Header.Set("Authorization", "Bearer channel-key")
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
		},
		channel: channel,
	}
	ra.copyHeaders(upstreamReq)

	assertTransparentProbeHeaders(t, upstreamReq.Header, transparentProbeUA, transparentProbeOrg)
	if got := upstreamReq.Header.Get("Accept-Encoding"); got != "gzip, deflate, br, zstd" {
		t.Fatalf("Accept-Encoding = %q, want client original preserved", got)
	}
	if got := upstreamReq.Header.Get("Authorization"); got != "Bearer channel-key" {
		t.Fatalf("outbound Authorization = %q, want channel credential only", got)
	}
	if upstreamReq.Host != "upstream.example" {
		t.Fatalf("outbound Host = %q, want upstream host", upstreamReq.Host)
	}
}

func TestTransparentResponsesRawCopyPathPreservesPairAndBusinessHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
	setTransparentProbeInboundHeaders(c.Request)

	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "transparent"},
	}
	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses/compact", nil)
	copyHeadersToUpstream(upstreamReq, c, channel, "channel-key", "application/json", false)
	applyCodexHeaderDefaultsForChannel(upstreamReq, nil, resolveFingerprintForChannel(channel), channel, c.Request.UserAgent(), c.Request.Header.Get("Originator"))

	assertTransparentProbeHeaders(t, upstreamReq.Header, transparentProbeUA, transparentProbeOrg)
	if _, ok := upstreamReq.Header["Accept-Encoding"]; ok {
		t.Fatalf("raw copy path must keep Accept-Encoding absent, got %q", upstreamReq.Header.Get("Accept-Encoding"))
	}
	if got := upstreamReq.Header.Get("Authorization"); got != "Bearer channel-key" {
		t.Fatalf("outbound Authorization = %q, want channel credential only", got)
	}
}

func TestTransparentResponsesAdminCustomHeadersWinAndAcceptEncodingStaysAbsent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	setTransparentProbeInboundHeaders(c.Request)

	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "transparent"},
		CustomHeader: []dbmodel.CustomHeader{
			{HeaderKey: "User-Agent", HeaderValue: "operator-agent/1.0"},
			{HeaderKey: "Originator", HeaderValue: "operator-originator"},
			{HeaderKey: "X-Custom-Business", HeaderValue: "admin-override"},
			{HeaderKey: "Accept-Encoding", HeaderValue: "identity"},
		},
	}
	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
	upstreamReq.Header.Set("Authorization", "Bearer channel-key")
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
		},
		channel: channel,
	}
	ra.copyHeaders(upstreamReq)

	if got := upstreamReq.Header.Get("User-Agent"); got != "operator-agent/1.0" {
		t.Fatalf("custom User-Agent = %q, want admin override", got)
	}
	if got := upstreamReq.Header.Get("Originator"); got != "operator-originator" {
		t.Fatalf("custom Originator = %q, want admin override", got)
	}
	if got := upstreamReq.Header.Get("X-Custom-Business"); got != "admin-override" {
		t.Fatalf("custom business header = %q, want admin override", got)
	}
	if got := upstreamReq.Header.Get("Accept-Encoding"); got != "gzip, deflate, br, zstd" {
		t.Fatalf("client Accept-Encoding must beat custom override, got %q", got)
	}
	if got := upstreamReq.Header.Get("Authorization"); got != "Bearer channel-key" {
		t.Fatalf("outbound Authorization = %q, want channel credential only", got)
	}

	rawReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses/compact", nil)
	copyHeadersToUpstream(rawReq, c, channel, "channel-key", "application/json", false)
	applyCodexHeaderDefaultsForChannel(rawReq, nil, resolveFingerprintForChannel(channel), channel, c.Request.UserAgent(), c.Request.Header.Get("Originator"))
	if got := rawReq.Header.Get("User-Agent"); got != "operator-agent/1.0" {
		t.Fatalf("raw custom User-Agent = %q, want admin override", got)
	}
	if got := rawReq.Header.Get("Originator"); got != "operator-originator" {
		t.Fatalf("raw custom Originator = %q, want admin override", got)
	}
	if got := rawReq.Header.Get("X-Custom-Business"); got != "admin-override" {
		t.Fatalf("raw custom business header = %q, want admin override", got)
	}
	if _, ok := rawReq.Header["Accept-Encoding"]; ok {
		t.Fatalf("raw codex invariant must still strip Accept-Encoding, got %q", rawReq.Header.Get("Accept-Encoding"))
	}
}

func TestPairedOfficialCodexIdentityPassesThroughUnderAuto(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	setTransparentProbeInboundHeaders(c.Request)

	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "auto"},
	}
	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
	upstreamReq.Header.Set("Authorization", "Bearer channel-key")
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
		},
		channel: channel,
	}
	ra.copyHeaders(upstreamReq)

	if got := upstreamReq.Header.Get("User-Agent"); got != transparentProbeUA {
		t.Fatalf("User-Agent = %q, want paired client UA", got)
	}
	if got := upstreamReq.Header.Get("Originator"); got != transparentProbeOrg {
		t.Fatalf("Originator = %q, want paired client originator", got)
	}
	if got := upstreamReq.Header.Get("X-Codex-Beta-Features"); got != "remote_compaction_v2" {
		t.Fatalf("business header lost: %q", got)
	}
	if _, ok := upstreamReq.Header["Session-Id"]; ok {
		t.Fatalf("auto mode must keep original client-trace stripping, got %q", upstreamReq.Header.Get("Session-Id"))
	}
	if got := upstreamReq.Header.Get("Accept-Encoding"); got != "gzip, deflate, br, zstd" {
		t.Fatalf("Accept-Encoding = %q, want client original preserved", got)
	}
	if got := upstreamReq.Header.Get("Authorization"); got != "Bearer channel-key" {
		t.Fatalf("outbound Authorization = %q, want channel credential only", got)
	}
	for _, name := range []string{"X-Api-Key", "X-Goog-Api-Key", "Cookie", "X-Admin-Auth", "X-Moxia-Plan", "X-Octopus-Plan"} {
		if _, ok := upstreamReq.Header[http.CanonicalHeaderKey(name)]; ok {
			t.Fatalf("%s must not be forwarded upstream", name)
		}
	}

	rawReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses/compact", nil)
	copyHeadersToUpstream(rawReq, c, channel, "channel-key", "application/json", false)
	applyCodexHeaderDefaultsForChannel(rawReq, nil, resolveFingerprintForChannel(channel), channel, c.Request.UserAgent(), c.Request.Header.Get("Originator"))
	if got := rawReq.Header.Get("User-Agent"); got != transparentProbeUA {
		t.Fatalf("raw User-Agent = %q, want paired client UA", got)
	}
	if got := rawReq.Header.Get("Originator"); got != transparentProbeOrg {
		t.Fatalf("raw Originator = %q, want paired client originator", got)
	}
	if _, ok := rawReq.Header["Accept-Encoding"]; ok {
		t.Fatalf("raw copy path must keep Accept-Encoding absent, got %q", rawReq.Header.Get("Accept-Encoding"))
	}
}

func TestUnpairedOrForeignIdentityDoesNotBypassCodexProfilePair(t *testing.T) {
	cases := []struct {
		name       string
		userAgent  string
		originator string
	}{
		{name: "unpaired codex family", userAgent: transparentProbeUA, originator: "other_originator"},
		{name: "paired non-codex client", userAgent: "curl/8.0.0", originator: "curl"},
		{name: "deprecated tui family", userAgent: "codex-tui/0.180.0 (Ubuntu)", originator: "codex-tui"},
	}
	for _, mode := range []string{"auto", "transparent"} {
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				c.Request.Header.Set("User-Agent", tc.userAgent)
				c.Request.Header.Set("Originator", tc.originator)

				channel := &dbmodel.Channel{
					Type:  outbound.OutboundTypeOpenAIResponse,
					Cloak: dbmodel.ChannelCloak{Mode: mode},
				}
				upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
				ra := &relayAttempt{
					relayRequest: &relayRequest{
						c:               c,
						inboundType:     inbound.InboundTypeOpenAIResponse,
						internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
					},
					channel: channel,
				}
				ra.copyHeaders(upstreamReq)

				if got := upstreamReq.Header.Get("User-Agent"); got != defaultCodexUserAgent {
					t.Fatalf("User-Agent = %q, want profile pair %q", got, defaultCodexUserAgent)
				}
				if got := upstreamReq.Header.Get("Originator"); got != defaultCodexOriginator {
					t.Fatalf("Originator = %q, want profile pair %q", got, defaultCodexOriginator)
				}
			})
		}
	}
}

func TestTransparentModeLeavesClaudeBehaviorUnchanged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", transparentProbeUA)
	c.Request.Header.Set("Originator", transparentProbeOrg)

	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeAnthropic,
		Cloak: dbmodel.ChannelCloak{Mode: "transparent"},
	}
	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/messages", nil)
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inboundType:     inbound.InboundTypeAnthropic,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "claude-opus-4-8"},
		},
		channel: channel,
	}
	ra.copyHeaders(upstreamReq)

	if got := upstreamReq.Header.Get("User-Agent"); got != defaultClaudeUserAgent {
		t.Fatalf("claude User-Agent = %q, want %q", got, defaultClaudeUserAgent)
	}
}

func TestTransparentModeUsesChannelConfigAndStripsSensitiveHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "curl/8.0.0")
	c.Request.Header.Set("Originator", "curl")
	c.Request.Header.Set("Session-Id", "foreign-session")
	c.Request.Header.Set("X-Custom-Business", "keep-me")
	c.Request.Header.Set("Authorization", "Bearer client-secret")
	c.Request.Header.Set("Cookie", "admin_session=client-secret")
	c.Request.Header.Set("X-Api-Key", "client-api-key")
	c.Request.Header.Set("X-Goog-Api-Key", "client-google-key")
	c.Request.Header.Set("X-Admin-Auth", "client-admin-secret")
	c.Request.Header.Set("X-Moxia-Plan", "client-plan")

	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "transparent"},
	}
	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
	upstreamReq.Header.Set("Authorization", "Bearer channel-key")
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
		},
		channel: channel,
	}
	ra.copyHeaders(upstreamReq)
	if got := upstreamReq.Header.Get("User-Agent"); got != defaultCodexUserAgent {
		t.Fatalf("User-Agent = %q, want profile pair %q", got, defaultCodexUserAgent)
	}
	if got := upstreamReq.Header.Get("Originator"); got != defaultCodexOriginator {
		t.Fatalf("Originator = %q, want profile pair %q", got, defaultCodexOriginator)
	}
	if got := upstreamReq.Header.Get("Session-Id"); got != "foreign-session" {
		t.Fatalf("transparent channel business header lost: %q", got)
	}
	if got := upstreamReq.Header.Get("X-Custom-Business"); got != "keep-me" {
		t.Fatalf("transparent custom business header lost: %q", got)
	}
	if got := upstreamReq.Header.Get("Authorization"); got != "Bearer channel-key" {
		t.Fatalf("Authorization = %q, want channel credential only", got)
	}
	for _, name := range []string{"Cookie", "X-Api-Key", "X-Goog-Api-Key", "X-Admin-Auth", "X-Moxia-Plan"} {
		if _, ok := upstreamReq.Header[http.CanonicalHeaderKey(name)]; ok {
			t.Fatalf("%s must not be forwarded upstream", name)
		}
	}

	// A deprecated TUI pair is still rewritten even in transparent mode.
	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	c2.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c2.Request.Header.Set("User-Agent", "codex-tui-rs/0.180.0 (Ubuntu)")
	c2.Request.Header.Set("Originator", "codex-tui-rs")
	upstreamReq2 := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
	ra2 := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c2,
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
		},
		channel: channel,
	}
	ra2.copyHeaders(upstreamReq2)
	if got := upstreamReq2.Header.Get("User-Agent"); got != defaultCodexUserAgent {
		t.Fatalf("tui User-Agent = %q, want profile pair %q", got, defaultCodexUserAgent)
	}
	if got := upstreamReq2.Header.Get("Originator"); got != defaultCodexOriginator {
		t.Fatalf("tui Originator = %q, want profile pair %q", got, defaultCodexOriginator)
	}
}

func TestSensitiveClientHeadersIndependentOfIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	identities := []struct {
		name, ua, org string
	}{
		{"paired-official", transparentProbeUA, transparentProbeOrg},
		{"foreign-curl", "curl/8.0.0", "curl"},
		{"unpaired-codex", transparentProbeUA, "other_originator"},
	}
	for _, mode := range []string{"auto", "transparent"} {
		for _, id := range identities {
			t.Run(mode+"/"+id.name, func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				c.Request.Header.Set("User-Agent", id.ua)
				c.Request.Header.Set("Originator", id.org)
				c.Request.Header.Set("Authorization", "Bearer client-secret")
				c.Request.Header.Set("Proxy-Authorization", "Basic client-proxy-secret")
				c.Request.Header.Set("X-Api-Key", "client-api-key")
				c.Request.Header.Set("X-Goog-Api-Key", "client-google-key")
				c.Request.Header.Set("Cookie", "admin_session=client-secret")
				c.Request.Header.Set("X-Admin-Auth", "client-admin-secret")
				c.Request.Header.Set("X-Moxia-Plan", "client-plan")
				c.Request.Header.Set("X-Octopus-Plan", "legacy-plan")
				c.Request.Header.Set("X-Custom-Business", "keep-me")

				channel := &dbmodel.Channel{
					Type:  outbound.OutboundTypeOpenAIResponse,
					Cloak: dbmodel.ChannelCloak{Mode: mode},
				}
				upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
				upstreamReq.Header.Set("Authorization", "Bearer channel-key")
				ra := &relayAttempt{
					relayRequest: &relayRequest{
						c:               c,
						inboundType:     inbound.InboundTypeOpenAIResponse,
						internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
					},
					channel: channel,
				}
				ra.copyHeaders(upstreamReq)
				assertSensitiveHeadersStripped(t, "relay", upstreamReq.Header)

				rawReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses/compact", nil)
				copyHeadersToUpstream(rawReq, c, channel, "channel-key", "application/json", false)
				assertSensitiveHeadersStripped(t, "raw", rawReq.Header)
			})
		}
	}
}

func assertSensitiveHeadersStripped(t *testing.T, path string, h http.Header) {
	t.Helper()
	if got := h.Get("Authorization"); got != "Bearer channel-key" {
		t.Fatalf("%s Authorization = %q, want channel credential only", path, got)
	}
	for _, name := range []string{
		"Proxy-Authorization", "X-Api-Key", "X-Goog-Api-Key", "Cookie",
		"X-Admin-Auth", "X-Moxia-Plan", "X-Octopus-Plan",
	} {
		if _, ok := h[http.CanonicalHeaderKey(name)]; ok {
			t.Fatalf("%s must not forward sensitive header %s", path, name)
		}
	}
}

func TestTransparentAllowedMultiValueClientHeadersKeepAllValuesAndOrder(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Add("X-Custom-Business", "first")
	c.Request.Header.Add("X-Custom-Business", "second")
	c.Request.Header.Add("X-Custom-Business", "third")
	c.Request.Header.Add("Accept-Encoding", "gzip")
	c.Request.Header.Add("Accept-Encoding", "br")

	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "transparent"},
	}
	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
	upstreamReq.Header.Add("X-Custom-Business", "adapter-old")
	upstreamReq.Header.Add("X-Custom-Business", "adapter-old-2")
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
		},
		channel: channel,
	}
	ra.copyHeaders(upstreamReq)

	if got, want := upstreamReq.Header.Values("X-Custom-Business"), []string{"first", "second", "third"}; !slices.Equal(got, want) {
		t.Fatalf("relay multi-value X-Custom-Business = %v, want %v", got, want)
	}
	if got, want := upstreamReq.Header.Values("Accept-Encoding"), []string{"gzip", "br"}; !slices.Equal(got, want) {
		t.Fatalf("relay multi-value Accept-Encoding = %v, want %v", got, want)
	}

	rawReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses/compact", nil)
	copyHeadersToUpstream(rawReq, c, channel, "channel-key", "application/json", false)
	if got, want := rawReq.Header.Values("X-Custom-Business"), []string{"first", "second", "third"}; !slices.Equal(got, want) {
		t.Fatalf("raw multi-value X-Custom-Business = %v, want %v", got, want)
	}
}
