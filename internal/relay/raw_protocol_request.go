package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

func rawProtocolCodexIdentity(payload map[string]any, clientSessionKey, actualModel string) *transformerModel.InternalLLMRequest {
	req := &transformerModel.InternalLLMRequest{Model: actualModel}
	sessionID := strings.TrimSpace(rawProtocolStringValue(payload["prompt_cache_key"]))
	if sessionID == "" {
		sessionID = strings.TrimSpace(clientSessionKey)
	}
	// Internal anchors are not client session ids: collapse them with the same
	// stableCodexUUID("auto-prompt-cache", ...) convention the normal relay path uses.
	if strings.HasPrefix(sessionID, autoPromptCacheKeyPrefix) || strings.HasPrefix(sessionID, routeSessionKeyHashScope+":") {
		sessionID = stableCodexUUID("auto-prompt-cache", sessionID)
	}
	if sessionID != "" {
		req.PromptCacheKey = &sessionID
	}
	if raw := rawProtocolJSONValue(payload["client_metadata"]); len(raw) > 0 {
		req.ClientMetadata = raw
	}
	return req
}

func rawProtocolJSONValue(value any) json.RawMessage {
	if value == nil {
		return nil
	}
	switch typed := value.(type) {
	case json.RawMessage:
		return append(json.RawMessage(nil), typed...)
	default:
		raw, err := json.Marshal(typed)
		if err != nil || len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil
		}
		return raw
	}
}

func isOpenAIWireChannelType(channelType outbound.OutboundType) bool {
	switch channelType {
	case outbound.OutboundTypeOpenAIChat,
		outbound.OutboundTypeCustomOpenAIChat,
		outbound.OutboundTypeOpenAIResponse,
		outbound.OutboundTypeOpenAIEmbedding:
		return true
	default:
		return false
	}
}

// rawProtocolAllowsChannel is the per-endpoint channel-type gate. The shared
// isOpenAIWireChannelType stays unchanged: audio, completions, moderations,
// rerank and responses_compact still accept Embedding (type 5). systemone is a
// decision protocol and must not be sent to an embedding channel; types 8/9
// serve only their own decisions / moderations endpoint.
func rawProtocolAllowsChannel(options RawProtocolOptions, channelType outbound.OutboundType) bool {
	// Type 7 serves only systemone, 8 only decisions, 9 only moderations. Every
	// other raw endpoint rejects them. systemone itself still accepts the previous
	// wire types except Embedding.
	switch channelType {
	case outbound.OutboundTypeSystemOne:
		return isSystemoneRawProtocol(options)
	case outbound.OutboundTypeOpenAIDecisions:
		return isDecisionsRawProtocol(options)
	case outbound.OutboundTypeOpenAIModeration:
		return isModerationsRawProtocol(options)
	}
	if !isOpenAIWireChannelType(channelType) {
		return false
	}
	if isSystemoneRawProtocol(options) && channelType == outbound.OutboundTypeOpenAIEmbedding {
		return false
	}
	return true
}

func rawDedicatedType(o RawProtocolOptions) (outbound.OutboundType, bool) {
	switch {
	case isDecisionsRawProtocol(o):
		return outbound.OutboundTypeOpenAIDecisions, true
	case isModerationsRawProtocol(o):
		return outbound.OutboundTypeOpenAIModeration, true
	case isSystemoneRawProtocol(o):
		return outbound.OutboundTypeSystemOne, true
	}
	return 0, false
}

// Lock before enrichment or reservation. A dedicated candidate stays decisive
// even if every one of its keys is unavailable, busy or failing.
func rawDedicatedTier(o RawProtocolOptions, g model.Group, locked bool) (model.Group, bool) {
	typ, ok := rawDedicatedType(o)
	if !ok {
		return g, false
	}
	items := op.GroupItemsOfType(g.Items, typ)
	if locked || len(items) > 0 {
		g.Items = items
		return g, true
	}
	return g, false
}

// A generic chat upstream may not implement an audit endpoint. Its real HTTP
// status (before error translation) must not poison shared chat health.
func rawUnsupportedOnGeneric(o RawProtocolOptions, typ outbound.OutboundType, status int) bool {
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed && status != http.StatusNotImplemented {
		return false
	}
	dedicated, ok := rawDedicatedType(o)
	return ok && typ != dedicated && typ != outbound.OutboundTypeCustomOpenAIChat && rawProtocolAllowsChannel(o, typ)
}

func rawProtocolTargetURL(channel *model.Channel, options RawProtocolOptions) (string, error) {
	baseURL := ""
	if channel != nil {
		baseURL = channel.GetBaseUrl()
	}
	endpoint := "/v1" + options.Endpoint
	if channel != nil {
		switch channel.Type {
		case outbound.OutboundTypeSystemOne:
			// Root, .../v1, and .../v1/systemone all land on /v1/systemone.
			return xurl.JoinOpenAIPath(baseURL, "/v1/systemone")
		case outbound.OutboundTypeOpenAIDecisions:
			// xurl's trim table does not know /v1/decisions, so trim the dedicated
			// endpoint first; root, /v1, full, short and prefixed bases all land here.
			return joinDedicatedRawProtocolPath(baseURL, "/v1/decisions", "/v1/decisions", "/decisions")
		case outbound.OutboundTypeOpenAIModeration:
			return joinDedicatedRawProtocolPath(baseURL, "/v1/moderations", "/v1/moderations", "/moderations")
		}
	}
	if channel != nil && channel.Type == outbound.OutboundTypeCustomOpenAIChat {
		return "", errCustomChannelNoFullURL
	}
	return xurl.JoinOpenAIPath(baseURL, endpoint)
}

func joinDedicatedRawProtocolPath(baseURL, target string, suffixes ...string) (string, error) {
	trimmed, err := xurl.TrimPathSuffixes(baseURL, suffixes...)
	if err != nil {
		return "", err
	}
	return xurl.JoinOpenAIPath(trimmed, target)
}

func isDecisionsRawProtocol(options RawProtocolOptions) bool {
	name := strings.Trim(strings.ToLower(options.Name), "/")
	endpoint := strings.Trim(strings.ToLower(options.Endpoint), "/")
	return name == "decisions" || endpoint == "decisions"
}

func isModerationsRawProtocol(options RawProtocolOptions) bool {
	name := strings.Trim(strings.ToLower(options.Name), "/")
	endpoint := strings.Trim(strings.ToLower(options.Endpoint), "/")
	return name == "moderations" || name == "moderation" || endpoint == "moderations" || endpoint == "moderation"
}

func isSystemoneRawProtocol(options RawProtocolOptions) bool {
	name := strings.ToLower(strings.Trim(strings.TrimSpace(options.Name), "/"))
	endpoint := strings.ToLower(strings.Trim(strings.TrimSpace(options.Endpoint), "/"))
	return name == "systemone" || endpoint == "systemone"
}

// isVideoCapableChannelType 是**视频创建专用**的「这个渠道类型能不能接视频」判据。
//
// 为什么不复用上面的 isOpenAIWireChannelType：那个函数同时服务音频 speech/
// transcriptions/translations、completions、moderations、rerank、responses_compact
// （见 internal/server/handlers/raw_protocol.go 的 Name 表）与视频创建，两边需要的
// 类型集合**本来就不一样**。从 isOpenAIWireChannelType 里删掉 Embedding 会顺手砍掉
// 嵌入渠道的音频/completions 那些能力——那是扩大伤害，不是修视频。所以拆成两张表：
// raw 那张保持原样，视频这张单独判。
//
// 为什么视频不该收 Embedding：嵌入渠道是算向量的账号，生成视频无意义。允许它只会把
// 「配置错了」推迟成上游的 502，用户看到一个说不清原因的失败。
//
// 🔴 与图片侧的差异是**显式声明**，不是巧合：
// 图片 isOpenAIImagesCompatibleChannelType = OpenAIChat / OpenAIResponse /
// CustomOpenAIChat，再经 isImagesEndpointCompatibleChannelType 加上 Gemini
// （Gemini 图片走它自己的 predict/generateContent 适配）；
// 视频这张**刻意不含 Gemini**：视频走 Gemini 原生协议还没接。
// 两张表的逐格差异由 channel_type_capability_matrix_test.go 的表驱动用例钉死，
// 改这里必须同步改那张表，否则测试红。
func isVideoCapableChannelType(channelType outbound.OutboundType) bool {
	switch channelType {
	case outbound.OutboundTypeOpenAIChat,
		outbound.OutboundTypeCustomOpenAIChat,
		outbound.OutboundTypeOpenAIResponse:
		return true
	default:
		return false
	}
}

func parseJSONModelAndStreamWithDefault(bc *bodycache.BodyCache, defaultModel string) (payload map[string]any, modelName string, stream bool, err error) {
	r, err := bc.NewReader()
	if err != nil {
		return nil, "", false, err
	}
	defer r.Close()

	body, err := io.ReadAll(r)
	if err != nil {
		return nil, "", false, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, "", false, errors.New("empty body")
	}

	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, "", false, errors.New("invalid json")
	}

	modelStr := strings.TrimSpace(defaultModel)
	if rawModel, ok := m["model"]; ok {
		value, ok := rawModel.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, "", false, errors.New("model is required")
		}
		modelStr = strings.TrimSpace(value)
	}
	if modelStr == "" {
		return nil, "", false, errors.New("model is required")
	}

	if v, ok := m["stream"]; ok {
		switch vv := v.(type) {
		case bool:
			stream = vv
		case string:
			stream = strings.EqualFold(strings.TrimSpace(vv), "true")
		case float64:
			stream = vv != 0
		}
	}

	return m, modelStr, stream, nil
}

func parseMultipartModelAndStreamWithDefault(bc *bodycache.BodyCache, boundary string, defaultModel string, hasWireField *bool) (modelName string, stream bool, err error) {
	r, err := bc.NewReader()
	if err != nil {
		return "", false, err
	}
	defer r.Close()

	mr := multipart.NewReader(r, boundary)
	modelName = strings.TrimSpace(defaultModel)

	for {
		part, err := mr.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", false, err
		}

		name := part.FormName()
		if name == "" {
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
			continue
		}

		switch name {
		case "model":
			if part.FileName() != "" {
				return "", false, errors.New("model must be a text field, not a file")
			}
			*hasWireField = true
			b, _ := io.ReadAll(io.LimitReader(part, 1024))
			modelName = strings.TrimSpace(string(b))
		case "stream":
			b, _ := io.ReadAll(io.LimitReader(part, 16))
			stream = strings.EqualFold(strings.TrimSpace(string(b)), "true")
		default:
			_, _ = io.Copy(io.Discard, part)
		}
		_ = part.Close()
	}

	if strings.TrimSpace(modelName) == "" {
		return "", false, errors.New("model is required")
	}
	return modelName, stream, nil
}
