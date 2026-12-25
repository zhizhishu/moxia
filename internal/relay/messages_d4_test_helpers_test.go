package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

type messagesCaptureShot struct {
	body   []byte
	header http.Header
}

type messagesCaptureUpstream struct {
	*httptest.Server
	mu    sync.Mutex
	shots []messagesCaptureShot
	reply func(http.ResponseWriter)
}

func newMessagesCaptureUpstream(t *testing.T, reply func(http.ResponseWriter)) *messagesCaptureUpstream {
	t.Helper()
	u := &messagesCaptureUpstream{reply: reply}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.shots = append(u.shots, messagesCaptureShot{body: body, header: r.Header.Clone()})
		u.mu.Unlock()
		u.reply(w)
	}))
	t.Cleanup(u.Server.Close)
	return u
}

func (u *messagesCaptureUpstream) baseURL() string { return u.URL }

func (u *messagesCaptureUpstream) captured() []messagesCaptureShot {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]messagesCaptureShot(nil), u.shots...)
}

func (u *messagesCaptureUpstream) hitCount() int {
	return len(u.captured())
}

func messagesAnthropicJSONReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"msg_ok","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`)
}

func createMessagesD4Channel(t *testing.T, upstreamURL, modelName string, mutate func(*dbmodel.Channel)) dbmodel.Channel {
	t.Helper()
	ch := dbmodel.Channel{
		Name:     "messages-d4-" + strings.ReplaceAll(t.Name(), "/", "-"),
		Type:     outbound.OutboundTypeAnthropic,
		Enabled:  true,
		Model:    modelName,
		Priority: 1,
		Cloak:    dbmodel.ChannelCloak{Mode: "never"},
		BaseUrls: []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "sk-messages-d4-channel"}},
	}
	if mutate != nil {
		mutate(&ch)
	}
	if err := op.ChannelCreate(&ch, t.Context()); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	return ch
}

func doMessagesD4Request(t *testing.T, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeAnthropic, c)
	return rec
}

func doMessagesD4RequestAs(t *testing.T, body string, headers map[string]string, apiKeyID, userID int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.Request = req
	c.Set("api_key_id", apiKeyID)
	c.Set("user_id", userID)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeAnthropic, c)
	return rec
}
