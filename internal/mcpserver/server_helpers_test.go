package mcpserver_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/auth"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

type bearerTransport struct {
	token   string
	scheme  string
	headers map[string]string
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	scheme := b.scheme
	if scheme == "" {
		scheme = "Bearer"
	}
	r.Header.Set("Authorization", scheme+" "+b.token)
	for name, value := range b.headers {
		r.Header.Set(name, value)
	}
	r.Header.Set("User-Agent", "mcp-test-client")
	return http.DefaultTransport.RoundTrip(r)
}

type connectOptions struct {
	sse        bool
	scheme     string
	headers    map[string]string
	mcpOptions *mcp.ClientOptions
}

func connect(t *testing.T, e *environment, key model.APIKey, sse bool) *mcp.ClientSession {
	t.Helper()
	return connectWith(t, e, key, connectOptions{sse: sse})
}

func connectWith(t *testing.T, e *environment, key model.APIKey, opts connectOptions) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "fake-image-client", Version: "1"}, opts.mcpOptions)
	httpClient := &http.Client{Transport: bearerTransport{token: key.APIKey, scheme: opts.scheme, headers: opts.headers}}
	var transport mcp.Transport = &mcp.StreamableClientTransport{Endpoint: e.server.URL + "/mcp", HTTPClient: httpClient}
	if opts.sse {
		transport = &mcp.SSEClientTransport{Endpoint: e.server.URL + "/mcp/sse", HTTPClient: httpClient}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	session, err := client.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callParams(session *mcp.ClientSession, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return session.CallTool(ctx, params)
}

func call(session *mcp.ClientSession, args map[string]any, name string) (*mcp.CallToolResult, error) {
	return callParams(session, &mcp.CallToolParams{Name: name, Arguments: args})
}

func mustCallTool(t *testing.T, session *mcp.ClientSession, args map[string]any, name string) *mcp.CallToolResult {
	t.Helper()
	result, err := call(session, args, name)
	if err != nil {
		t.Fatalf("%s call: %v", name, err)
	}
	return result
}

func toolNames(list *mcp.ListToolsResult) []string {
	names := make([]string, 0, len(list.Tools))
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func mustGenerate(t *testing.T, session *mcp.ClientSession) {
	t.Helper()
	result, err := call(session, map[string]any{"prompt": "a fake octopus", "n": 1}, "generate_image")
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || len(result.Content) != 2 {
		t.Fatalf("generate result = %+v", result)
	}
	img, ok := result.Content[0].(*mcp.ImageContent)
	if !ok || img.MIMEType != "image/png" || base64.StdEncoding.EncodeToString(img.Data) != pngBase64 {
		t.Fatalf("image = %+v", result.Content[0])
	}
}

type toolFailure struct {
	status  int
	code    string
	message string
}

func parseToolFailure(t *testing.T, result *mcp.CallToolResult) toolFailure {
	t.Helper()
	if result == nil || !result.IsError || len(result.Content) != 1 {
		t.Fatalf("tool failure = %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("tool failure content = %T", result.Content[0])
	}
	matches := regexp.MustCompile(`^\[status=([0-9]+) code=([^ \]]+)(?: upstream_code=([^ \]]+))?\] (.*)$`).FindStringSubmatch(text.Text)
	if matches == nil {
		t.Fatalf("unexpected tool error format: %q", text.Text)
	}
	status, err := strconv.Atoi(matches[1])
	if err != nil {
		t.Fatalf("tool error status %q: %v", matches[1], err)
	}
	return toolFailure{status: status, code: matches[2], message: matches[4]}
}

type discoveredImageModels struct {
	Models []struct {
		ID              string `json:"id"`
		ImageGeneration bool   `json:"image_generation"`
		Capabilities    struct {
			Generation string `json:"generation"`
			Edit       string `json:"edit"`
		} `json:"capabilities"`
		Priced bool `json:"priced"`
		Price  *struct {
			PerCall float64 `json:"per_call"`
		} `json:"price"`
	} `json:"models"`
	ImageModels         []string `json:"image_models"`
	GenerateToolEnabled bool     `json:"generate_tool_enabled"`
	EditToolEnabled     bool     `json:"edit_tool_enabled"`
	Summary             string   `json:"summary"`
	Notes               []string `json:"notes"`
}

func decodeImageModels(t *testing.T, result *mcp.CallToolResult) discoveredImageModels {
	t.Helper()
	if result == nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("image models result = %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("image models content = %T", result.Content[0])
	}
	var decoded discoveredImageModels
	if err := json.Unmarshal([]byte(text.Text), &decoded); err != nil {
		t.Fatalf("image models JSON: %v (%s)", err, text.Text)
	}
	return decoded
}

type progressCollector struct {
	mu     sync.Mutex
	notes  []*mcp.ProgressNotificationParams
	signal chan struct{}
}

func newProgressCollector() *progressCollector {
	return &progressCollector{signal: make(chan struct{}, 1)}
}

func (p *progressCollector) handle(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
	note := *req.Params
	p.mu.Lock()
	p.notes = append(p.notes, &note)
	p.mu.Unlock()
	if p.signal != nil {
		select {
		case p.signal <- struct{}{}:
		default:
		}
	}
}

// waitFor blocks until ready accepts the collected notifications and returns
// that snapshot. It is event driven, never a sleep: the timeout only bounds how
// long a notification already on the wire may take to reach the handler, and on
// expiry the caller sees exactly what arrived.
func (p *progressCollector) waitFor(t *testing.T, ready func([]*mcp.ProgressNotificationParams) bool) []*mcp.ProgressNotificationParams {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		notes := p.snapshot()
		if ready(notes) {
			return notes
		}
		select {
		case <-p.signal:
		case <-timer.C:
			return p.snapshot()
		}
	}
}

func (p *progressCollector) snapshot() []*mcp.ProgressNotificationParams {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.notes)
}

func createKey(t *testing.T, e *environment, user model.User, supportedModels string) model.APIKey {
	t.Helper()
	secret := auth.GenerateAPIKey()
	key := model.APIKey{UserID: user.ID, Name: "extra-key-" + secret, APIKey: secret, Enabled: true, MaxCost: 50, SupportedModels: supportedModels}
	if err := op.APIKeyCreate(&key, e.ctx); err != nil {
		t.Fatal(err)
	}
	return key
}

func createChannel(t *testing.T, e *environment, name string) {
	t.Helper()
	channel := model.Channel{Name: name, Enabled: true, Type: outbound.OutboundTypeOpenAIChat, Model: name, Priority: 1,
		BaseUrls: []model.BaseUrl{{URL: e.upstream}}, Keys: []model.ChannelKey{{Enabled: true, ChannelKey: auth.GenerateAPIKey()}}}
	if err := op.ChannelCreate(&channel, e.ctx); err != nil {
		t.Fatal(err)
	}
}
