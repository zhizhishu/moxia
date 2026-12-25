package relay

// 进程内、按 API Key ID 显式启用的安全诊断捕获。
//
// 这是独立于 log_mode=debug 的可选路径：不读数据库设置、不读环境变量、不写持久开关、
// 不改变运行日志级别，默认关闭。只有调用 enableScopedDebugCapture(正整数) 的当前进程
// 会为那个精确的 API Key ID 挂上记录器；ID<=0 或其他 ID 都不采集。
//
// 只保存协议字段的安全投影与时序：入站认证头/Cookie 不落任何值，未知头只留头名与
// 隐藏标记；响应头里的 Set-Cookie/颁发凭据和任意回显凭据都隐藏；超长值先检查再截断。
// 采集只读请求/响应对象，不改动真实传输字节。

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

var (
	scopedDebugCaptureMu  sync.RWMutex
	scopedDebugCaptureIDs = map[int]int{}
)

// enableScopedDebugCapture 显式启用某个正整数 API Key ID 的进程内安全诊断；
// 返回的清理函数可重复调用且幂等。负数/零 ID 直接拒绝。
func enableScopedDebugCapture(apiKeyID int) (func(), error) {
	if apiKeyID <= 0 {
		return nil, errors.New("scoped debug capture requires a positive api key id")
	}
	scopedDebugCaptureMu.Lock()
	scopedDebugCaptureIDs[apiKeyID]++
	scopedDebugCaptureMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			scopedDebugCaptureMu.Lock()
			if scopedDebugCaptureIDs[apiKeyID] <= 1 {
				delete(scopedDebugCaptureIDs, apiKeyID)
			} else {
				scopedDebugCaptureIDs[apiKeyID]--
			}
			scopedDebugCaptureMu.Unlock()
		})
	}, nil
}

func scopedDebugCaptureActive(apiKeyID int) bool {
	if apiKeyID <= 0 {
		return false
	}
	scopedDebugCaptureMu.RLock()
	_, ok := scopedDebugCaptureIDs[apiKeyID]
	scopedDebugCaptureMu.RUnlock()
	return ok
}

func newDebugRecorderForAPIKey(apiKeyID int, start time.Time, inbound http.Header) *debugRecorder {
	if scopedDebugCaptureActive(apiKeyID) {
		return newScopedDebugRecorder(start, inbound)
	}
	return newDebugRecorder(start, inbound)
}

func newScopedDebugRecorder(start time.Time, inbound http.Header) *debugRecorder {
	if start.IsZero() {
		start = time.Now()
	}
	secrets := scopedInboundSecrets(inbound)
	return &debugRecorder{
		start:         start,
		scoped:        true,
		scopedSecrets: secrets,
		inbound:       scopedHeaderProjection(inbound, secrets, true),
	}
}

// scopedSensitiveHeader 覆盖大小写与常见别名/后缀；宁可过度隐藏也不保存凭据。
func scopedSensitiveHeader(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return true
	}
	switch n {
	case "authorization", "proxy-authorization", "authentication",
		"cookie", "cookie2", "set-cookie",
		"api-key", "apikey", "api_key", "key":
		return true
	}
	for _, token := range []string{
		"authorization", "api-key", "api_key", "apikey",
		"cookie", "token", "secret", "password", "passwd",
		"credential", "auth", "session",
	} {
		if strings.Contains(n, token) {
			return true
		}
	}
	return strings.HasSuffix(n, "-key") || strings.HasSuffix(n, "_key")
}

// scopedProtocolHeader 是允许保留值的安全协议元数据精确白名单；其它头只保存名字与隐藏标记。
func scopedProtocolHeader(name string) bool {
	return scopedProtocolHeaderShape(name) != nil
}

// scopedProtocolHeaderShape returns the exact value-shape check for a safe header.
func scopedProtocolHeaderShape(name string) func(string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "accept", "accept-encoding", "accept-language", "cache-control",
		"connection", "content-encoding", "server", "transfer-encoding",
		"user-agent", "anthropic-beta", "openai-beta", "x-codex-beta-features",
		"x-codex-exclude", "x-codex-exclude-stream-fields":
		return scopedPrintableHeader
	case "content-length", "openai-processing-ms", "x-stainless-timeout",
		"x-stainless-read-timeout", "x-stainless-connect-timeout", "x-stainless-retry-count":
		return scopedDigitsHeader
	case "originator", "x-request-id", "request-id", "x-stainless-lang",
		"x-stainless-runtime", "x-stainless-runtime-version", "x-stainless-package-version",
		"x-stainless-os", "x-stainless-arch", "x-stainless-helper-method",
		"x-codex-window-id", "x-codex-installation-id":
		return scopedTokenHeader
	case "content-type":
		return scopedMediaTypeHeader
	case "date":
		return scopedHTTPDateHeader
	case "retry-after":
		return scopedRetryAfterHeader
	case "anthropic-version":
		return scopedVersionDateHeader
	case "x-codex-turn-metadata":
		return scopedJSONObjectHeader
	case "x-openai-internal-codex-responses-lite":
		return scopedBoolHeader
	default:
		return nil
	}
}

func scopedPrintableHeader(v string) bool {
	if strings.TrimSpace(v) == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

func scopedTokenHeader(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.ContainsRune("!#$%&'*+-.^_`|~:/", rune(c)) {
			continue
		}
		return false
	}
	return true
}

func scopedDigitsHeader(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

func scopedVersionDateHeader(v string) bool {
	if len(v) != 10 || v[4] != '-' || v[7] != '-' {
		return false
	}
	for i, c := range []byte(v) {
		if i == 4 || i == 7 {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func scopedHTTPDateHeader(v string) bool {
	_, err := http.ParseTime(v)
	return err == nil
}

func scopedMediaTypeHeader(v string) bool {
	if !scopedPrintableHeader(v) {
		return false
	}
	_, _, err := mime.ParseMediaType(v)
	return err == nil
}

func scopedRetryAfterHeader(v string) bool {
	return scopedDigitsHeader(v) || scopedHTTPDateHeader(v)
}

func scopedJSONObjectHeader(v string) bool {
	trimmed := strings.TrimSpace(v)
	return strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed))
}

func scopedBoolHeader(v string) bool {
	return strings.EqualFold(v, "true") || strings.EqualFold(v, "false")
}

func scopedInboundSecrets(h http.Header) []string {
	if len(h) == 0 {
		return nil
	}
	var out []string
	for name, values := range h {
		if !scopedSensitiveHeader(name) {
			continue
		}
		for _, raw := range values {
			out = addHeaderCredential(out, name, raw)
		}
	}
	return out
}

func scopedHeaderCredentials(h http.Header, values []string) []string {
	for name, entries := range h {
		if !scopedSensitiveHeader(name) {
			continue
		}
		for _, raw := range entries {
			values = addHeaderCredential(values, name, raw)
		}
	}
	return values
}

func scopedHeaderProjection(h http.Header, secrets []string, inbound bool) []dbmodel.RelayLogDebugHeader {
	if len(h) == 0 {
		return nil
	}
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]dbmodel.RelayLogDebugHeader, 0, min(len(names), dbmodel.RelayLogDebugMaxHeaders))
	for _, name := range names {
		if len(out) >= dbmodel.RelayLogDebugMaxHeaders {
			break
		}
		if scopedSensitiveHeader(name) {
			if inbound {
				// 入站认证头/Cookie 连名字都不保存，避免把凭据形态带进日志。
				continue
			}
			out = append(out, dbmodel.RelayLogDebugHeader{
				Name:  truncateUTF8(name, 128),
				Value: dbmodel.RelayLogDebugHeaderHiddenTag,
			})
			continue
		}
		value := dbmodel.RelayLogDebugHeaderHiddenTag
		if scopedProtocolHeader(name) {
			value = scopedHeaderValue(name, h[name], secrets)
		}
		out = append(out, dbmodel.RelayLogDebugHeader{
			Name:  truncateUTF8(name, 128),
			Value: value,
		})
	}
	return out
}

// scopedHeaderValue 在截断前检查所有重复值：任一值形态不符、命中已知凭据或凭据形状就整头隐藏。
func scopedHeaderValue(name string, values []string, secrets []string) string {
	if len(values) == 0 {
		return dbmodel.RelayLogDebugHeaderHiddenTag
	}
	shape := scopedProtocolHeaderShape(name)
	if shape == nil {
		return dbmodel.RelayLogDebugHeaderHiddenTag
	}
	for _, raw := range values {
		if raw == "" {
			continue
		}
		if !shape(raw) || adminSafeUpstreamText(raw, secrets...) != raw {
			return dbmodel.RelayLogDebugHeaderHiddenTag
		}
	}
	joined := strings.Join(values, ", ")
	if !scopedJoinedHeaderSafe(joined) {
		return dbmodel.RelayLogDebugHeaderHiddenTag
	}
	return truncateUTF8(joined, dbmodel.RelayLogDebugMaxHeaderValue)
}

func scopedJoinedHeaderSafe(v string) bool {
	if strings.TrimSpace(v) == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

func scopedDebugURL(u *url.URL, secrets []string) string {
	if u == nil {
		return ""
	}
	projected := *u
	projected.User = nil
	projected.RawQuery = ""
	projected.ForceQuery = false
	projected.Fragment = ""
	projected.RawFragment = ""
	raw := adminSafeUpstreamText(projected.String(), secrets...)
	return truncateUTF8(raw, dbmodel.RelayLogDebugMaxHeaderValue*2)
}

func (c *debugCall) endScoped(req *http.Request, resp *http.Response, err error) {
	if c == nil || c.d == nil {
		return
	}
	_ = err // 传输错误文本不进入安全诊断；只保留状态与时序。
	headerMs := time.Since(c.sentAt).Milliseconds()
	secrets := append([]string(nil), c.secrets...)
	secrets = append(secrets, c.headerSecrets...)
	secrets = append(secrets, c.d.scopedSecrets...)
	if req != nil {
		secrets = scopedHeaderCredentials(req.Header, secrets)
	}
	if resp != nil {
		secrets = scopedHeaderCredentials(resp.Header, secrets)
	}
	c.secrets = secrets

	var method, urlStr string
	var reqHeaders []dbmodel.RelayLogDebugHeader
	if req != nil {
		method = req.Method
		if req.URL != nil {
			urlStr = scopedDebugURL(req.URL, secrets)
		}
		reqHeaders = scopedHeaderProjection(req.Header, secrets, false)
	}
	var status int
	var respHeaders []dbmodel.RelayLogDebugHeader
	if resp != nil {
		status = resp.StatusCode
		respHeaders = scopedHeaderProjection(resp.Header, secrets, false)
	}
	c.d.mu.Lock()
	c.rec.Method = method
	c.rec.URL = urlStr
	c.rec.HeaderMs = headerMs
	c.rec.Status = status
	c.rec.RequestHeaders = reqHeaders
	c.rec.ResponseHeaders = respHeaders
	c.rec.Error = ""
	c.rec.ErrorBody = ""
	c.rec.Notes = nil
	c.d.mu.Unlock()
}

func scopedProjectRoute(route *dbmodel.RelayLogDebugRoute) {
	if route == nil {
		return
	}
	route.GroupName = ""
	route.Trace = ""
}

func scopedProjectInfo(info *dbmodel.RelayLogDebugInfo) {
	if info == nil {
		return
	}
	for i := range info.Calls {
		info.Calls[i].ChannelName = ""
		info.Calls[i].Error = ""
		info.Calls[i].ErrorBody = ""
		info.Calls[i].Notes = nil
	}
	for i := range info.Routes {
		scopedProjectRoute(&info.Routes[i])
	}
}
