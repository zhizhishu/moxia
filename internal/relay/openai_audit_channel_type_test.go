package relay

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	trmodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

var (
	rawDecisions   = RawProtocolOptions{Name: "decisions", Endpoint: "/decisions"}
	rawModerations = RawProtocolOptions{Name: "moderations", Endpoint: "/moderations"}
)

// 类型 8/9 只服务自己的审计端点：放行本端点，拒绝交叉与所有聊天类 raw wire。
// 同时钉住共享的 isOpenAIWireChannelType 没被收窄：旧 0/1/5/6 仍接 decisions /
// moderations / rerank，嵌入渠道仍不能接 systemone。
func TestOpenAIAuditChannelRawProtocolGates(t *testing.T) {
	cases := []struct {
		name    string
		typ     outbound.OutboundType
		options RawProtocolOptions
		want    bool
	}{
		{"decisions serves decisions", outbound.OutboundTypeOpenAIDecisions, rawDecisions, true},
		{"decisions by name only", outbound.OutboundTypeOpenAIDecisions, RawProtocolOptions{Name: "decisions"}, true},
		{"decisions rejects moderations", outbound.OutboundTypeOpenAIDecisions, rawModerations, false},
		{"decisions rejects chat", outbound.OutboundTypeOpenAIDecisions, RawProtocolOptions{Name: "chat", Endpoint: "/chat/completions"}, false},
		{"decisions rejects responses", outbound.OutboundTypeOpenAIDecisions, RawProtocolOptions{Name: "responses", Endpoint: "/responses"}, false},
		{"decisions rejects embeddings", outbound.OutboundTypeOpenAIDecisions, RawProtocolOptions{Name: "embeddings", Endpoint: "/embeddings"}, false},
		{"decisions rejects systemone", outbound.OutboundTypeOpenAIDecisions, RawProtocolOptions{Name: "systemone", Endpoint: "/systemone"}, false},
		{"decisions rejects rerank", outbound.OutboundTypeOpenAIDecisions, RawProtocolOptions{Name: "rerank", Endpoint: "/rerank"}, false},
		{"moderation serves moderations", outbound.OutboundTypeOpenAIModeration, rawModerations, true},
		{"moderation serves single moderation name", outbound.OutboundTypeOpenAIModeration, RawProtocolOptions{Name: "moderation"}, true},
		{"moderation rejects decisions", outbound.OutboundTypeOpenAIModeration, rawDecisions, false},
		{"moderation rejects chat", outbound.OutboundTypeOpenAIModeration, RawProtocolOptions{Name: "chat", Endpoint: "/chat/completions"}, false},
		{"moderation rejects responses", outbound.OutboundTypeOpenAIModeration, RawProtocolOptions{Name: "responses", Endpoint: "/responses"}, false},
		{"moderation rejects embeddings", outbound.OutboundTypeOpenAIModeration, RawProtocolOptions{Name: "embeddings", Endpoint: "/embeddings"}, false},
		{"moderation rejects systemone", outbound.OutboundTypeOpenAIModeration, RawProtocolOptions{Name: "systemone", Endpoint: "/systemone"}, false},
		{"moderation rejects rerank", outbound.OutboundTypeOpenAIModeration, RawProtocolOptions{Name: "rerank", Endpoint: "/rerank"}, false},
	}
	for _, tc := range cases {
		if got := rawProtocolAllowsChannel(tc.options, tc.typ); got != tc.want {
			t.Errorf("%s: type %d allowed = %v, want %v", tc.name, tc.typ, got, tc.want)
		}
	}

	for _, legacy := range []outbound.OutboundType{
		outbound.OutboundTypeOpenAIChat,
		outbound.OutboundTypeOpenAIResponse,
		outbound.OutboundTypeOpenAIEmbedding,
		outbound.OutboundTypeCustomOpenAIChat,
	} {
		if !isOpenAIWireChannelType(legacy) {
			t.Fatalf("isOpenAIWireChannelType(%d) must stay true", legacy)
		}
		if !rawProtocolAllowsChannel(rawModerations, legacy) {
			t.Fatalf("legacy type %d must still serve moderations", legacy)
		}
	}
	if isOpenAIWireChannelType(outbound.OutboundTypeOpenAIDecisions) || isOpenAIWireChannelType(outbound.OutboundTypeOpenAIModeration) {
		t.Fatal("types 8/9 must not join the shared OpenAI wire table")
	}
	if !rawProtocolAllowsChannel(rawDecisions, outbound.OutboundTypeOpenAIResponse) {
		t.Fatal("legacy Responses channels must still serve decisions")
	}
	if !rawProtocolAllowsChannel(RawProtocolOptions{Name: "rerank", Endpoint: "/rerank"}, outbound.OutboundTypeOpenAIEmbedding) {
		t.Fatal("legacy rerank must still accept Embedding")
	}
	if rawProtocolAllowsChannel(RawProtocolOptions{Name: "systemone", Endpoint: "/systemone"}, outbound.OutboundTypeOpenAIEmbedding) {
		t.Fatal("systemone must still reject Embedding")
	}
}

// rawProtocolTargetURL：根、/v1、完整端点、前缀 + 短后缀 + query 都归一到 /v1/decisions
// 与 /v1/moderations；xurl 不认 /v1/decisions 时也不能拼出重复端点。
func TestOpenAIAuditChannelRawProtocolTargetURL(t *testing.T) {
	cases := []struct {
		name    string
		typ     outbound.OutboundType
		baseURL string
		want    string
	}{
		{"decisions root", outbound.OutboundTypeOpenAIDecisions, "https://upstream.example", "https://upstream.example/v1/decisions"},
		{"decisions /v1", outbound.OutboundTypeOpenAIDecisions, "https://upstream.example/v1", "https://upstream.example/v1/decisions"},
		{"decisions full endpoint", outbound.OutboundTypeOpenAIDecisions, "https://upstream.example/v1/decisions", "https://upstream.example/v1/decisions"},
		{"decisions prefix short suffix query", outbound.OutboundTypeOpenAIDecisions, "https://upstream.example/api/paas/v4/decisions?api-version=9", "https://upstream.example/api/paas/v4/v1/decisions?api-version=9"},
		{"moderation root", outbound.OutboundTypeOpenAIModeration, "https://upstream.example", "https://upstream.example/v1/moderations"},
		{"moderation /v1", outbound.OutboundTypeOpenAIModeration, "https://upstream.example/v1", "https://upstream.example/v1/moderations"},
		{"moderation full endpoint", outbound.OutboundTypeOpenAIModeration, "https://upstream.example/v1/moderations", "https://upstream.example/v1/moderations"},
		{"moderation prefix short suffix query", outbound.OutboundTypeOpenAIModeration, "https://upstream.example/api/paas/v4/moderations?api-version=9", "https://upstream.example/api/paas/v4/v1/moderations?api-version=9"},
	}
	for _, tc := range cases {
		options := RawProtocolOptions{Endpoint: "/decisions", Name: "decisions"}
		if tc.typ == outbound.OutboundTypeOpenAIModeration {
			options = RawProtocolOptions{Endpoint: "/moderations", Name: "moderations"}
		}
		got, err := rawProtocolTargetURL(&dbmodel.Channel{Type: tc.typ, BaseUrls: []dbmodel.BaseUrl{{URL: tc.baseURL}}}, options)
		if err != nil {
			t.Fatalf("%s: rawProtocolTargetURL: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: target = %q, want %q", tc.name, got, tc.want)
		}
	}

	for _, typ := range []outbound.OutboundType{outbound.OutboundTypeOpenAIDecisions, outbound.OutboundTypeOpenAIModeration} {
		options := RawProtocolOptions{Endpoint: "/decisions", Name: "decisions"}
		if typ == outbound.OutboundTypeOpenAIModeration {
			options = RawProtocolOptions{Endpoint: "/moderations", Name: "moderations"}
		}
		if _, err := rawProtocolTargetURL(&dbmodel.Channel{Type: typ, BaseUrls: []dbmodel.BaseUrl{{URL: "http://[::1"}}}, options); err == nil {
			t.Fatalf("type %d must return a URL-build error for an unusable base URL", typ)
		}
	}

	// nil / custom / systemone 的既有语义不变。
	if got, err := rawProtocolTargetURL(nil, rawDecisions); err != nil || got != "/v1/decisions" {
		t.Fatalf("nil channel target = %q, %v", got, err)
	}
	if _, err := rawProtocolTargetURL(&dbmodel.Channel{Type: outbound.OutboundTypeCustomOpenAIChat}, rawDecisions); !errors.Is(err, errCustomChannelNoFullURL) {
		t.Fatalf("custom channel error = %v, want errCustomChannelNoFullURL", err)
	}
	if got, err := rawProtocolTargetURL(&dbmodel.Channel{Type: outbound.OutboundTypeSystemOne, BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example/v1/systemone"}}}, RawProtocolOptions{Name: "systemone", Endpoint: "/systemone"}); err != nil || got != "https://upstream.example/v1/systemone" {
		t.Fatalf("systemone target = %q, %v", got, err)
	}
	if got, err := rawProtocolTargetURL(&dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse, BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example"}}}, rawDecisions); err != nil || got != "https://upstream.example/v1/decisions" {
		t.Fatalf("legacy decisions target = %q, %v", got, err)
	}
}

// 真实 Handler 的聊天选路必须跳过类型 8/9，且跳过原因要落在路由尝试记录里——
// 只看「没打上游」会把 unsupported adapter 之类的巧合也当成绿。
func TestOpenAIAuditChannelsAreNotUsedForChat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	cases := []struct {
		name   string
		typ    outbound.OutboundType
		reason string
	}{
		{"decisions", outbound.OutboundTypeOpenAIDecisions, "openai_decisions channels only serve /v1/decisions"},
		{"moderation", outbound.OutboundTypeOpenAIModeration, "openai_moderations channels only serve /v1/moderations"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(upstream.Close)
			modelName := "audit-not-chat-" + tc.name
			newSystemoneChannel(t, ctx, "audit-only-"+tc.name, tc.typ, upstream.URL, modelName)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+modelName+`","messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Content-Type", "application/json")
			c.Request = req
			Handler(inbound.InboundTypeOpenAIChat, c)
			if atomic.LoadInt32(&hits) != 0 {
				t.Fatalf("chat routing contacted a type %d channel %d times", tc.typ, hits)
			}
			if rec.Code == http.StatusOK {
				t.Fatalf("chat request must not succeed on a type %d channel, body %s", tc.typ, rec.Body.String())
			}
			assertSystemoneSkip(t, ctx, tc.reason)
		})
	}
}

// 竞速候选同样排除 8/9：即使人工勾了 embeddings 能力位也不能绕过。
func TestGroupRaceRejectsOpenAIAuditChannelTypes(t *testing.T) {
	for _, typ := range []outbound.OutboundType{outbound.OutboundTypeOpenAIDecisions, outbound.OutboundTypeOpenAIModeration} {
		channel := &dbmodel.Channel{
			Type:         typ,
			Enabled:      true,
			RaceMode:     true,
			Capabilities: []string{dbmodel.CapabilityEmbeddings},
		}
		embedding := &trmodel.InternalLLMRequest{RawAPIFormat: trmodel.APIFormatOpenAIEmbedding}
		if groupRaceChannelCompatible(embedding, channel) {
			t.Fatalf("type %d with embeddings capability must not join an embedding race", typ)
		}
		chat := &trmodel.InternalLLMRequest{Messages: []trmodel.Message{{Role: "user"}}}
		if groupRaceChannelCompatible(chat, channel) {
			t.Fatalf("type %d must not join a chat race", typ)
		}
	}
}

// 8/9 不穿任何 CLI 身份：generic UA 非 Claude/Codex、无 Originator、空 TLS face。
func TestOpenAIAuditChannelsHaveNoCLIIdentity(t *testing.T) {
	for _, typ := range []outbound.OutboundType{outbound.OutboundTypeOpenAIDecisions, outbound.OutboundTypeOpenAIModeration} {
		ch := &dbmodel.Channel{
			Type:  typ,
			Cloak: dbmodel.ChannelCloak{Mode: "always", Shape: "codex"},
		}
		if got := channelTLSFace(ch); got != "" {
			t.Fatalf("type %d TLS face = %q, want empty", typ, got)
		}
		if codexIdentityActive(ch) {
			t.Fatalf("type %d must not wear a codex identity", typ)
		}
		req, err := http.NewRequest(http.MethodPost, "https://upstream.example/v1/decisions", nil)
		if err != nil {
			t.Fatal(err)
		}
		ApplyChannelWireHeaders(req, ChannelWireHeaderOptions{Channel: ch})
		ua := strings.ToLower(req.Header.Get("User-Agent"))
		if ua == "" || strings.Contains(ua, "codex") || strings.Contains(ua, "claude") {
			t.Fatalf("type %d user agent = %q, want a generic identity", typ, req.Header.Get("User-Agent"))
		}
		if req.Header.Get("Originator") != "" {
			t.Fatalf("type %d synthesized originator %q", typ, req.Header.Get("Originator"))
		}
	}
}
