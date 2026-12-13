package mcpserver_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zhizhishu/moxia/internal/mcpserver"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/requestsource"
)

func testMCPCallLogs(t *testing.T, e *environment, session *mcp.ClientSession) {
	t.Helper()
	before := len(logs(t))
	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = pngBase64
	}
	for _, tc := range []struct {
		tool, endpoint, path string
		args                 map[string]any
		failed               bool
	}{
		{"list_image_models", "mcp_list_image_models", "/mcp/list_image_models", nil, false},
		{"generate_image", "images_generations", "/mcp/generate_image", map[string]any{"n": 0}, true},
		{"edit_image", "images_edits", "/mcp/edit_image", map[string]any{"prompt": "edit", "images": tooMany}, true},
		{"generate_image", "images_generations", "/v1/images/generations", map[string]any{"prompt": "fake", "model": "not-allowed"}, true},
	} {
		result := mustCallTool(t, session, tc.args, tc.tool)
		rows := logs(t)[before:]
		if result.IsError != tc.failed || len(rows) != 1 {
			t.Fatalf("%s failed=%v, rows=%d", tc.tool, result.IsError, len(rows))
		}
		before++
		row := rows[0]
		if row.RequestSource == nil || *row.RequestSource != "mcp" || row.RequestEndpoint != tc.endpoint || row.RequestPath != tc.path ||
			row.UserID != e.users[0].ID || row.APIKeyID != e.keys[0].ID || row.UserName != e.users[0].Username ||
			row.RequestAPIKeyName != e.keys[0].Name || row.RequestIP == "" || !strings.Contains(row.RequestUserAgent, "mcp-test-client") {
			t.Fatalf("wrong tool identity for %s: %+v", tc.tool, row)
		}
		if row.ChannelId != 0 || row.TotalAttempts != 0 || row.Cost != 0 || row.ImageCount != 0 || (row.Error != "") != tc.failed ||
			row.RequestContent != "" || row.ResponseContent != "" || strings.Contains(row.Error, pngBase64) {
			t.Fatalf("unexpected billing, failure or content for %s", tc.tool)
		}
	}
}

func testMCPDeliveryFailure(t *testing.T, e *environment) {
	t.Helper()
	key := e.keys[0]
	before := len(logs(t))
	spent := op.StatsAPIKeyGet(key.ID)
	// Simulate a charged retry winner followed by a malformed image envelope.
	loopback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slot := requestsource.MCPLogSlotFromContext(r.Context())
		if slot == nil || !slot.Capture(&model.RelayLog{
			UserID: key.UserID, APIKeyID: key.ID, RequestAPIKeyName: key.Name, UserName: e.users[0].Username,
			ChannelId: 9, RequestEndpoint: "images_generations", RequestPath: r.URL.Path,
			Cost: 0.25, FinalOutputCost: 0.25, ImageCount: 1, TotalAttempts: 2,
			Attempts: []model.ChannelAttempt{
				{ChannelID: 8, Status: model.AttemptFailed},
				{ChannelID: 9, Status: model.AttemptSuccess},
			},
		}) {
			t.Error("missing relay log slot")
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	proxy := &environment{server: httptest.NewServer(mcpserver.NewHandler(loopback))}
	t.Cleanup(proxy.server.Close)
	session := connect(t, proxy, key, false)
	result := mustCallTool(t, session, map[string]any{"prompt": "demo"}, "generate_image")
	rows := logs(t)[before:]
	if !result.IsError || len(rows) != 1 {
		t.Fatalf("delivery failed=%v rows=%d", result.IsError, len(rows))
	}
	row := rows[0]
	if row.Error == "" || row.RequestSource == nil || *row.RequestSource != "mcp" || row.ChannelId != 9 ||
		row.TotalAttempts != 2 || len(row.Attempts) != 2 || row.ImageCount != 1 || row.Cost != 0.25 || row.FinalOutputCost != 0.25 {
		t.Fatalf("lost settled retry: %+v", row)
	}
	if got := op.StatsAPIKeyGet(key.ID); got.InputCost != spent.InputCost || got.OutputCost != spent.OutputCost {
		t.Fatal("tool log finalization charged the key again")
	}
}
