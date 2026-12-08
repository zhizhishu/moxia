package mcpserver

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

const maxBodyBytes = 192 << 20

func enabled(key model.SettingKey) bool {
	on, err := op.SettingGetBool(key)
	return err == nil && on
}

type legacyEntry struct {
	handler *mcp.SSEHandler
	readers int
}

func NewHandler(loopback http.Handler) http.Handler {
	getServer := func(r *http.Request) *mcp.Server { return newServer(loopback, r) }
	streamable := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
		SessionTimeout: 30 * time.Minute, MaxRequestBodyBytes: maxBodyBytes,
		PropagateRequestCancellation: true,
	})
	// Legacy SSE has no SDK token/session binding. Separate its session registry
	// by key, and discard the registry when its last GET stream ends.
	var mu sync.Mutex
	legacy := make(map[string]*legacyEntry)
	transport := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			streamable.ServeHTTP(w, r)
			return
		}
		id := auth.TokenInfoFromContext(r.Context()).UserID
		mu.Lock()
		entry := legacy[id]
		if r.Method == http.MethodGet {
			if entry == nil {
				entry = &legacyEntry{handler: mcp.NewSSEHandler(getServer, &mcp.SSEOptions{MaxRequestBodyBytes: maxBodyBytes})}
				legacy[id] = entry
			}
			entry.readers++
		}
		mu.Unlock()
		if entry == nil {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet {
			defer func() {
				mu.Lock()
				defer mu.Unlock()
				entry.readers--
				if entry.readers == 0 {
					delete(legacy, id)
				}
			}()
		}
		entry.handler.ServeHTTP(w, r)
	})
	verified := auth.RequireBearerToken(func(ctx context.Context, token string, r *http.Request) (*auth.TokenInfo, error) {
		key, _, err := middleware.ValidateAPIKey(ctx, token)
		if err != nil {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{UserID: strconv.Itoa(key.ID), Extra: map[string]any{"request": r}}, nil
	}, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(transport)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !enabled(model.SettingKeyMCPEnabled) {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/mcp" && r.URL.Path != "/mcp/sse" {
			http.NotFound(w, r)
			return
		}
		fields := strings.Fields(r.Header.Get("Authorization"))
		if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") || r.URL.Query().Has("key") || r.URL.Query().Has("api_key") || r.URL.Query().Has("access_token") {
			http.Error(w, "Authorization: Bearer API key required", http.StatusUnauthorized)
			return
		}
		// The SDK middleware is case-insensitive, but the loopback /v1/*
		// authenticator trims the exact "Bearer " prefix. Canonicalize a clone
		// before the SDK captures the caller request, preserving every other
		// header and the token identity (fields[1]) unchanged.
		canonicalHeader := r.Header.Clone()
		canonicalHeader.Set("Authorization", "Bearer "+fields[1])
		forward := r.Clone(r.Context())
		forward.Header = canonicalHeader
		verified.ServeHTTP(w, forward)
	})
}

func newServer(loopback http.Handler, initial *http.Request) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "moxia-image", Version: "1.0.0"}, &mcp.ServerOptions{
		// Tool availability follows admin settings, which are read per request.
		// Clients are never sent notifications/tools/list_changed for those
		// switches, so do not advertise listChanged. Explicit false also stops
		// the SDK from inferring ListChanged:true from AddTool.
		Capabilities: &mcp.ServerCapabilities{
			Logging: &mcp.LoggingCapabilities{},
			Tools:   &mcp.ToolCapabilities{ListChanged: false},
		},
	})
	generate, edit := imageTool(false), imageTool(true)
	models := imageModelsTool()
	s.AddTool(generate, imageToolHandler(loopback, initial, false))
	s.AddTool(edit, imageToolHandler(loopback, initial, true))
	s.AddTool(models, imageModelsHandler(loopback, initial))
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				list := &mcp.ListToolsResult{Tools: []*mcp.Tool{}}
				if enabled(model.SettingKeyMCPEnabled) {
					if enabled(model.SettingKeyMCPGenerateEnabled) {
						list.Tools = append(list.Tools, generate)
					}
					if enabled(model.SettingKeyMCPEditEnabled) {
						list.Tools = append(list.Tools, edit)
					}
					if imageModelsToolEnabled() {
						list.Tools = append(list.Tools, models)
					}
				}
				return list, nil
			}
			return next(ctx, method, req)
		}
	})
	return s
}

func imageModelsToolEnabled() bool {
	return enabled(model.SettingKeyMCPEnabled) &&
		(enabled(model.SettingKeyMCPGenerateEnabled) || enabled(model.SettingKeyMCPEditEnabled))
}

func imageToolHandler(loopback http.Handler, initial *http.Request, edit bool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		key := model.SettingKeyMCPGenerateEnabled
		if edit {
			key = model.SettingKeyMCPEditEnabled
		}
		if !enabled(model.SettingKeyMCPEnabled) || !enabled(key) {
			return toolError(403, "tool is disabled"), nil
		}
		caller := requestCaller(initial, req)
		requestCtx, cancel := coupleCallerContext(ctx, caller)
		defer cancel()
		reporter := startImageProgress(requestCtx, req, edit)
		if reporter != nil {
			defer reporter.stop()
		}
		result := callImage(requestCtx, loopback, caller, req.Params.Arguments, edit)
		if reporter != nil && result != nil && !result.IsError {
			reporter.complete(requestCtx, "image ready")
		}
		return result, nil
	}
}

func imageModelsHandler(loopback http.Handler, initial *http.Request) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !imageModelsToolEnabled() {
			return toolError(403, "tool is disabled"), nil
		}
		if err := decodeImageModelsArguments(req.Params.Arguments); err != nil {
			return toolError(400, "list_image_models does not accept arguments"), nil
		}
		caller := requestCaller(initial, req)
		if caller == nil {
			return toolError(401, "caller request is unavailable"), nil
		}
		return listImageModels(ctx, loopback, caller, enabled(model.SettingKeyMCPGenerateEnabled), enabled(model.SettingKeyMCPEditEnabled)), nil
	}
}

// requestCaller returns the HTTP request that authenticated this tool call. The
// SDK session outlives initialization, so the per-call request is preferred and
// the initialization request is only a fallback for transports that do not
// attach request metadata.
func requestCaller(initial *http.Request, req *mcp.CallToolRequest) *http.Request {
	caller := initial
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		if r, ok := req.Extra.TokenInfo.Extra["request"].(*http.Request); ok {
			caller = r
		}
	}
	return caller
}

// coupleCallerContext cancels the tool context when the caller's HTTP request
// ends, as well as when the SDK cancels the MCP request.
func coupleCallerContext(ctx context.Context, caller *http.Request) (context.Context, context.CancelFunc) {
	requestCtx, cancel := context.WithCancel(ctx)
	if caller == nil {
		return requestCtx, cancel
	}
	stop := context.AfterFunc(caller.Context(), cancel)
	return requestCtx, func() {
		stop()
		cancel()
	}
}
