package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/requestsource"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// Only the public identity snapshot travels with the authenticated request.
type logOwner struct {
	keyID    int
	keyName  string
	userID   int
	userName string
}

// Wrap tools/call, not individual handlers: even an unknown tool or rejected
// arguments must leave a row. No argument or response bytes are copied here.
func recordToolCall(ctx context.Context, initial *http.Request, req *mcp.CallToolRequest, next mcp.MethodHandler) (mcp.Result, error) {
	start := time.Now()
	slot := requestsource.NewMCPLogSlot()
	result, err := next(requestsource.WithMCPLogSlot(ctx, slot), "tools/call", req)
	row := slot.Finalize()
	if row == nil {
		row = localToolLog(initial, req, slot.LoopbackPath(), start)
	}
	source := "mcp"
	row.RequestSource = &source
	row.UseTime = max(row.UseTime, int(time.Since(start).Milliseconds()))
	tool, _ := result.(*mcp.CallToolResult)
	if row.Error == "" && (err != nil || tool == nil || tool.IsError) {
		recordToolFailure(row, tool)
	}
	if logErr := op.RelayLogAdd(context.WithoutCancel(ctx), *row); logErr != nil {
		log.Warnf("failed to save MCP tool log: %v", logErr)
	}
	return result, err
}

func localToolLog(initial *http.Request, req *mcp.CallToolRequest, path string, start time.Time) *model.RelayLog {
	var token *auth.TokenInfo
	if initial != nil {
		token = auth.TokenInfoFromContext(initial.Context())
	}
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		token = req.Extra.TokenInfo
	}
	var owner logOwner
	if token != nil && token.Extra != nil {
		owner, _ = token.Extra["owner"].(logOwner)
	}
	caller := requestCaller(initial, req)
	var callerUA, clientIP string
	if caller != nil {
		callerUA = caller.UserAgent()
		clientIP = middleware.ResolveClientIP(&gin.Context{Request: caller})
	}
	ua := []rune(mcpUserAgent(callerUA))
	row := &model.RelayLog{
		Time:              start.Unix(),
		UserID:            owner.userID,
		UserName:          owner.userName,
		APIKeyID:          owner.keyID,
		RequestAPIKeyName: owner.keyName,
		RequestIP:         clientIP,
		RequestUserAgent:  string(ua[:min(len(ua), 512)]),
	}
	switch req.Params.Name {
	case "generate_image":
		row.RequestEndpoint = "images_generations"
		row.RequestPath = pickNonEmpty(path, "/mcp/generate_image")
	case "edit_image":
		row.RequestEndpoint = "images_edits"
		row.RequestPath = pickNonEmpty(path, "/mcp/edit_image")
	case "list_image_models":
		row.RequestEndpoint, row.RequestPath = "mcp_list_image_models", "/mcp/list_image_models"
	default:
		row.RequestEndpoint, row.RequestPath = "mcp_unknown", "/mcp/unknown"
	}
	return row
}

// Parse only the status we generate in toolError. An upstream message or a
// malformed argument name can contain arbitrary data, including base64.
func recordToolFailure(row *model.RelayLog, tool *mcp.CallToolResult) {
	status := http.StatusBadRequest
	if tool != nil && len(tool.Content) > 0 {
		if text, ok := tool.Content[0].(*mcp.TextContent); ok {
			_, _ = fmt.Sscanf(text.Text, "[status=%d", &status)
		}
	}
	row.ErrorStatus = normalizeToolStatus(status)
	row.ErrorCode = errorCodeForStatus(row.ErrorStatus)
	row.Error = defaultErrorMessage(row.ErrorCode)
	if row.ImageCount > 0 {
		row.Error = "MCP image delivery failed: " + row.Error
	}
}
