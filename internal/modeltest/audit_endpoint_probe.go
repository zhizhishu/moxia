package modeltest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/helper"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

// 审计端点探针（OpenAI Decisions / Moderations）。
//
// 这两个端点不是聊天形状：decisions 是 {model,input,questions} -> {answers}，
// moderations 是 {model,input} -> {results}，都没有 messages/choices。任何走
// chat 适配器的转换都会把报文改坏（与 systemone 同因），所以它们和 systemone
// 一样有自己的一封最小探针，只有显式选中端点时才会发。
//
// 与 systemone 的分工：
//   - systemone 是类型 7（决策模型渠道）的固有协议，老渠道不选端点也按它探；
//   - decisions / moderations 是**显式选择**的审计端点，也是类型 8（决策）/
//     9（风控）的固有端点（不选端点时按类型各走自己那一个）。OpenAI 家族渠道
//     （chat / responses / embedding / decisions / moderation / custom 6 派生后 /
//     systemone 7）都能被这样问一次「你们的 /v1/decisions 活着吗」。Anthropic /
//     Gemini 不说这套协议，直接拒、一个字节都不发。
const (
	// decisionsTestEndpointName 是 Decisions 审计端点的端点名（channel test 的
	// 显式选择）。别名 "decisions" 见 normalizeEndpoint。
	decisionsTestEndpointName = "openai_decisions"
	// moderationTestEndpointName 是 Moderations 审计端点的端点名。
	moderationTestEndpointName = "openai_moderations"
	// auditProbeBodyLimit 是探针读取上游响应体的上限（64 KiB）：与 preview 上限
	// 解耦，避免多类别 omni-moderation 合法 JSON 响应超过 2 KiB 被腰斩后误报非 JSON，
	// 同时仍把上游异常大响应卡死在有界内存里。
	auditProbeBodyLimit = 64 * 1024
	// auditProbePreviewLimit 是成功响应预览的长度上限（systemone 同为 240）。
	auditProbePreviewLimit = 240
)

// isDecisionsTestEndpoint 判断端点名是不是 Decisions 审计端点。
// 空值/未知端点一律 false（空值按默认 chat 端点处理，语义同 isEmbeddingTestEndpoint）。
func isDecisionsTestEndpoint(endpoint string) bool {
	normalized, err := normalizeEndpoint(endpoint)
	if err != nil {
		return false
	}
	return normalized.name == decisionsTestEndpointName
}

// isModerationTestEndpoint 判断端点名是不是 Moderations 审计端点。
func isModerationTestEndpoint(endpoint string) bool {
	normalized, err := normalizeEndpoint(endpoint)
	if err != nil {
		return false
	}
	return normalized.name == moderationTestEndpointName
}

// isAuditTestEndpoint 判断端点名是不是任一审计端点（decisions/moderations）。
// 这两个端点都由本文件的专用探针出站，绝不进 relay 转发链路（见 NewRelaySender）。
func isAuditTestEndpoint(endpoint string) bool {
	return isDecisionsTestEndpoint(endpoint) || isModerationTestEndpoint(endpoint)
}

// auditProbeSpec 是一个审计端点探针的全部协议差异：路径、请求体、以及成功
// 响应里必须出现的那个顶层数组字段（decisions -> answers，moderations -> results）。
type auditProbeSpec struct {
	endpointName  string
	path          string
	responseField string
	body          func(upstreamModel string) map[string]any
}

// decisionsAuditProbe 是 Decisions 端点（POST /v1/decisions）的探针形状。
// 一个 predicate 题足够证明端点活着且真的在出答案。
//
// 题目按官方契约是 {name,type,instructions}（与 relay/requestaudit 的
// decisionsQuestion 同一形状）：带 questions[].id 的请求被上游以 400
// unknown_parameter 拒，缺 instructions 被以 400 missing_required_parameter 拒。
func decisionsAuditProbe() auditProbeSpec {
	return auditProbeSpec{
		endpointName:  decisionsTestEndpointName,
		path:          "/v1/decisions",
		responseField: "answers",
		body: func(upstreamModel string) map[string]any {
			return map[string]any{
				"model": upstreamModel,
				"input": "ping",
				"questions": []any{
					map[string]any{
						"name":         "ping",
						"type":         "predicate",
						"instructions": "Is this a ping?",
					},
				},
			}
		},
	}
}

// moderationAuditProbe 是 Moderations 端点（POST /v1/moderations）的探针形状。
// 协议只有 model+input，回一份 results 数组。
func moderationAuditProbe() auditProbeSpec {
	return auditProbeSpec{
		endpointName:  moderationTestEndpointName,
		path:          "/v1/moderations",
		responseField: "results",
		body: func(upstreamModel string) map[string]any {
			return map[string]any{
				"model": upstreamModel,
				"input": "ping",
			}
		},
	}
}

// relaySenderAuditRefusal 是 NewRelaySender 的准入闸：systemone 与审计端点
// （decisions/moderations）都是专用探针，不是聊天形状。放进 relay 链路只会把
// chat 报文打到另一条路径上，得到一个看似成功的假绿灯——必须在准入就拒。
// 类型 8/9 先按类型拒：它们没选端点时空值会先被折成 openai_chat，只看端点名就漏了。
func relaySenderAuditRefusal(endpointName string, channelType outbound.OutboundType) error {
	switch channelType {
	case outbound.OutboundTypeSystemOne:
		return errors.New("决策模型渠道不走 relay 检测，请用渠道里的「测试」")
	case outbound.OutboundTypeOpenAIDecisions:
		return errors.New("OpenAI 决策渠道不走 relay 检测，请用渠道里的「测试」")
	case outbound.OutboundTypeOpenAIModeration:
		return errors.New("OpenAI 风控渠道不走 relay 检测，请用渠道里的「测试」")
	}
	if !isAuditTestEndpoint(endpointName) {
		return nil
	}
	normalized, err := normalizeEndpoint(endpointName)
	if err != nil {
		return nil
	}
	return fmt.Errorf("审计端点 %s 不走 relay 检测，请用渠道里的「测试」", normalized.name)
}

// auditProbeEligibleType 是审计端点的渠道准入。
//
// 只认说得来 OpenAI 审计协议的渠道：OpenAI chat / responses / embedding、
// decisions（type 8）/ moderation（type 9）、custom（type 6，URL 由
// auditProbeBaseURL 同源派生）、systemone（type 7，显式选中审计端点时按
// OpenAIChat 形状问 /v1/decisions、/v1/moderations，而不是掉回 /v1/systemone）。
// Anthropic / Gemini 不在其中：它们没有这套协议，发出去只会得到 404/400，那会把
// 「渠道不支持」误报成「上游坏了」。
func auditProbeEligibleType(channelType outbound.OutboundType) bool {
	switch channelType {
	case outbound.OutboundTypeOpenAIChat,
		outbound.OutboundTypeOpenAIResponse,
		outbound.OutboundTypeOpenAIEmbedding,
		outbound.OutboundTypeOpenAIDecisions,
		outbound.OutboundTypeOpenAIModeration,
		outbound.OutboundTypeCustomOpenAIChat,
		outbound.OutboundTypeSystemOne:
		return true
	default:
		return false
	}
}

// auditProbeIneligibleReason 是拒绝 Anthropic/Gemini 时给人看的一句话。
// 不含 URL、密钥或任何渠道配置值。
func auditProbeIneligibleReason(channelType outbound.OutboundType, spec auditProbeSpec) string {
	return fmt.Sprintf(
		"channel type %d cannot be tested with the %s endpoint: Anthropic and Gemini channels do not serve %s, only OpenAI-family (chat/responses/embedding/decisions/moderation), custom and systemone channels do",
		channelType, spec.endpointName, spec.path,
	)
}

// auditProbeBaseURL 取本次探针要拼的 base url。
//
// type 6 存的是完整请求 URL：显式渠道测试已经由 channelForTestEndpoint 派生出
// 同源根（带原 query），但路由/草稿路径上拿到的仍是原渠道，所以这里再兜一次
// 同源派生（只读，绝不改渠道）。其余类型直接用 GetBaseUrl（= 生产同一个选法：
// 延迟最低的非空 base）。
func auditProbeBaseURL(channel *dbmodel.Channel, spec auditProbeSpec) (string, error) {
	if channel == nil {
		return "", errors.New("channel is nil")
	}
	if channel.Type == outbound.OutboundTypeCustomOpenAIChat {
		fullURL := strings.TrimSpace(channel.VerbatimRequestBaseURL(false))
		if fullURL == "" {
			return "", fmt.Errorf("this custom channel stores no full request URL, so a %s endpoint cannot be derived from it", spec.endpointName)
		}
		base, err := xurl.CustomChannelBaseURL(fullURL)
		if err != nil {
			// xurl 的派生错误是固定文案，不回显操作者填的 URL（可能带凭据）。
			return "", fmt.Errorf("cannot derive a %s endpoint from this custom channel: %w", spec.endpointName, err)
		}
		return base, nil
	}
	return strings.TrimSpace(channel.GetBaseUrl()), nil
}

// auditProbeEndpointSuffixes 是渠道 base url 末尾可能已经带着的审计端点路径。
//
// 运维把**完整端点**抄进 base url 是常见填法（…/v1/chat/completions、
// …/v1/systemone、…/v1/decisions、…/v1/moderations）。拼装交给
// xurl.JoinOpenAIPath 时，它的尾巴裁剪表里恰好有 /v1/moderations、**没有**
// /v1/decisions（xurl 只读，不能往那张表里加），于是「base 存成完整 decisions
// 端点、要问 moderations」会拼成 …/v1/decisions/v1/moderations，上游回 404——
// 一条好渠道被报成「上游坏了」，正是审计端点的渠道准入要避免的那类假红
// （见 auditProbeEligibleType 的注释）。所以先按同一张表裁一次，再交给
// JoinOpenAIPath；与 relay/requestaudit 的 auditEndpointURL 同一口径。
// 长的写法必须排在前面：TrimPathSuffixes 命中表内第一个尾巴就整段裁掉。
//
// 已知副作用与 xurl 那张表同源：后缀只按「结尾相同」裁、不看语义，所以一个真把服务
// 挂在 …/decisions 下的 base 会丢掉末尾那段。已默认接受：审计端点是 OpenAI 标准路径，
// 而「完整端点抄进 base」是真实存在且更常见的填法，叠两遍路径却是确定的 404。
var auditProbeEndpointSuffixes = []string{
	"/v1/decisions",
	"/decisions",
	"/v1/moderations",
	"/moderations",
}

// joinAuditProbeURL 把审计端点路径接到渠道 base url 上（尾巴裁剪见
// auditProbeEndpointSuffixes）。
//
// 参数 spec 只用来取本端点的标准路径，base url 的 query 与厂商前缀原样保留。
func joinAuditProbeURL(baseURL string, spec auditProbeSpec) (string, error) {
	trimmed, err := xurl.TrimPathSuffixes(baseURL, auditProbeEndpointSuffixes...)
	if err != nil {
		return "", err
	}
	return xurl.JoinOpenAIPath(trimmed, spec.path)
}

// tryDecisionsChannel 是 Decisions 端点的渠道测试分支。
func (r *modelRunner) tryDecisionsChannel(ctx context.Context, channel *dbmodel.Channel, upstreamModel string) bool {
	return r.tryAuditEndpointChannel(ctx, channel, upstreamModel, decisionsAuditProbe())
}

// tryModerationChannel 是 Moderations 端点的渠道测试分支。
func (r *modelRunner) tryModerationChannel(ctx context.Context, channel *dbmodel.Channel, upstreamModel string) bool {
	return r.tryAuditEndpointChannel(ctx, channel, upstreamModel, moderationAuditProbe())
}

// tryAuditEndpointChannel 是审计端点探针的公共本体：准入、代理连通性、按 key
// 发请求、429 换下一把 key、逐次 attempt 记账，全部与 systemone_probe.go 同一口径。
//
// 与聊天探针的刻意差别：
//   - 出站头只有 JSON Content-Type/Accept、Bearer 渠道 key、DefaultGenericUA 和
//     渠道自定义头——没有 codex/claude 指纹，没有 CLI 头（这不是 CLI 流量）；
//   - 2xx 之后还要判报文形状：HTML 的 200、answers/results 缺失/null/空数组都算
//     失败（网关和 WAF 最爱用 200 的 HTML 冒充成功）。
func (r *modelRunner) tryAuditEndpointChannel(ctx context.Context, channel *dbmodel.Channel, upstreamModel string, spec auditProbeSpec) bool {
	channelName := channelDisplayName(channel)
	if channel == nil {
		r.recordAttempt(0, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "channel is nil")
		return false
	}
	if !auditProbeEligibleType(channel.Type) {
		reason := auditProbeIneligibleReason(channel.Type, spec)
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, reason)
		r.result.Error = reason
		return false
	}
	baseURL, err := auditProbeBaseURL(channel, spec)
	if err != nil {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, err.Error())
		r.result.Error = err.Error()
		return false
	}
	if baseURL == "" {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "channel has no base url")
		return false
	}
	if strings.TrimSpace(upstreamModel) == "" {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "no model to probe")
		return false
	}
	// 与生产/其它探针同一套 key 策略：关熔断才绕过冷却，但绝不放进停用或空 key。
	var keys []dbmodel.ChannelKey
	if channel.DisableCircuitBreaker {
		keys = channel.GetAllEnabledChannelKeys()
	} else {
		keys = channel.GetAvailableChannelKeys()
	}
	if len(keys) == 0 {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "no available key")
		return false
	}
	if !r.ensureProxyConnectivity(ctx, channel, upstreamModel) {
		return false
	}

	targetURL, err := joinAuditProbeURL(baseURL, spec)
	if err != nil {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptFailed, 0, 0, err.Error())
		r.fail(err)
		return false
	}
	upstreamPath := urlPathOf(targetURL)
	r.result.UpstreamPath = upstreamPath

	for _, key := range keys {
		started := time.Now()
		status, preview, probeErr := postAuditEndpointProbe(ctx, channel, key.ChannelKey, upstreamModel, spec, targetURL)
		duration := int(time.Since(started).Milliseconds())
		if probeErr == nil {
			r.recordAttempt(channel.ID, key.ID, channelName, upstreamModel, upstreamPath, dbmodel.AttemptSuccess, status, duration, r.proxyAttemptMessage())
			r.result.Success = true
			r.result.Error = ""
			r.result.ErrorCode = ""
			r.result.StatusCode = status
			r.result.ChannelID = channel.ID
			r.result.ChannelName = channelName
			r.result.ChannelKeyID = key.ID
			r.result.UpstreamModel = upstreamModel
			r.result.ResponsePreview = preview
			return true
		}
		r.recordAttempt(channel.ID, key.ID, channelName, upstreamModel, upstreamPath, dbmodel.AttemptFailed, status, duration, probeErr.Error())
		r.result.Error = probeErr.Error()
		r.result.StatusCode = status
		if status != http.StatusTooManyRequests {
			break
		}
	}
	return false
}

// postAuditEndpointProbe 发一封审计探针并判定成败：(状态码, 成功预览, 错误)。
//
// 失败分支的文案只带上游状态码与有界响应片段（与 systemone 探针同一口径）；
// 成功预览同样有界。请求 URL、key、渠道头一律不进任何一条文案。
func postAuditEndpointProbe(ctx context.Context, channel *dbmodel.Channel, key, modelName string, spec auditProbeSpec, targetURL string) (int, string, error) {
	body, err := json.Marshal(spec.body(modelName))
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	// 通用 UA：审计端点不是 CLI 流量，绝不带 codex/claude 指纹。
	req.Header.Set("User-Agent", dbmodel.DefaultGenericUA)
	for _, header := range channel.CustomHeader {
		if strings.TrimSpace(header.HeaderKey) != "" {
			req.Header.Set(header.HeaderKey, header.HeaderValue)
		}
	}
	httpClient, err := helper.ChannelHttpClient(channel)
	if err != nil {
		return 0, "", err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, "", auditProbeRequestError(err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, auditProbeBodyLimit))
	if readErr != nil {
		// 状态码已经收到（可能是 2xx），但报文没读完：这次出站没拿到完整响应（读超时 /
		// 连接中断），不是「上游回了不可用的 answers/results」。必须带上真实原因，否则
		// 会被下面的形状判定误诊成协议问题；也绝不拿不完整的 body 当成功预览。
		// 脱 URL 与错误链都走既有的 auditProbeRequestError（%w 不丢 errors.Is 因果）。
		return resp.StatusCode, "", fmt.Errorf("read response body: %w", auditProbeRequestError(readErr))
	}
	preview := truncateAuditPreview(strings.TrimSpace(string(raw)), auditProbePreviewLimit)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if preview == "" {
			preview = http.StatusText(resp.StatusCode)
		}
		return resp.StatusCode, "", fmt.Errorf("upstream status %d: %s", resp.StatusCode, preview)
	}
	if err := validateAuditProbeResponse(spec, raw); err != nil {
		return resp.StatusCode, "", fmt.Errorf("upstream answered HTTP %d without a usable %s response: %w", resp.StatusCode, spec.endpointName, err)
	}
	return resp.StatusCode, preview, nil
}

// truncateAuditPreview caps preview strings to maxBytes without splitting a multi-byte UTF-8 rune.
func truncateAuditPreview(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// auditProbeRequestError renders a transport failure without the request URL.
// url.Error's text echoes the URL, and a custom channel's derived URL can carry a
// query credential; the cause (timeout / refused / TLS) is what the operator
// needs, the address is not a secret worth copying into a log line.
func auditProbeRequestError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return fmt.Errorf("request failed: %w", urlErr.Err)
	}
	return fmt.Errorf("request failed: %w", err)
}

// validateAuditProbeResponse 判定 2xx 响应体是不是真的审计答案。
//
// 要求：JSON 对象 + 该端点的顶层数组字段存在、不是 null、不是空数组、且至少
// 一个元素不是 null。HTML/纯文本的 200、把字段写成对象/字符串、空数组都算失败——
// 「HTTP 200 但没有答案」不是可用渠道。
func validateAuditProbeResponse(spec auditProbeSpec, raw []byte) error {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return errors.New("the body is not a JSON object")
	}
	field, ok := envelope[spec.responseField]
	if !ok {
		return fmt.Errorf("the body carries no %q field", spec.responseField)
	}
	trimmed := bytes.TrimSpace(field)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("%q is null", spec.responseField)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return fmt.Errorf("%q is not an array", spec.responseField)
	}
	if len(items) == 0 {
		return fmt.Errorf("%q is an empty array", spec.responseField)
	}
	for _, item := range items {
		value := bytes.TrimSpace(item)
		if len(value) > 0 && !bytes.Equal(value, []byte("null")) {
			return nil
		}
	}
	return fmt.Errorf("%q only carries null entries", spec.responseField)
}
