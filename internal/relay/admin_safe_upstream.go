package relay

import (
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/xredact"
)

// 上游侧文本的凭据遮蔽（B01）。
//
// 用户口径（本轮拍板）：管理员诊断里**只**遮蔽渠道自己的上游凭据，用户请求内容里出现的
// 任何密钥一律原样保留，供管理员审查。
//
// 只用于上游派生的诊断摘要、传输错误、协议头与 URL，不用于管理员失败文档。
// 绝不允许把它套到 internalRequest.RawRequest、提示词、入站头这些**用户侧**内容上——
// admin_redaction_test.go 有一条反向检查盯着这件事。
//
// 与 clientSafeUpstreamMessage 的关系：两者共用同一套替换（精确值 + 凭据形状），区别只在
// 用途；名字分开是为了让「这段文本是上游来的还是用户来的」在代码里一眼可读。

// adminSafeUpstreamText 遮蔽一段**上游侧**文本里的渠道凭据。
//
// exactSecrets 传本次 attempt 的 attemptSecretValues（渠道 key 本体、各 base URL 原文与
// host）：精确替换是硬保证，不依赖格式猜测；随后 xredact 兜住 Bearer/sk-/AIza/AKIA/JWT 等
// 明显凭据形状（上游回显别人的 key 也一并遮蔽）。
func adminSafeUpstreamText(msg string, exactSecrets ...string) string {
	if msg == "" || len(exactSecrets) == 0 {
		return clientSafeUpstreamText(msg)
	}
	// Longest first: a shorter configured value may be the prefix of the actual
	// credential. Replace in one pass, without ever rewriting the marker itself.
	secrets := append([]string(nil), exactSecrets...)
	sort.SliceStable(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	pairs := make([]string, 0, 2*len(secrets))
	for i, s := range secrets {
		if s != "" && (i == 0 || s != secrets[i-1]) {
			pairs = append(pairs, s, "[已省略]")
		}
	}
	return clientSafeUpstreamText(strings.NewReplacer(pairs...).Replace(msg))
}

// The audit/transport-error list also contains the channel's whole base URL
// and host. Those are useful evidence here, not credentials. Observe a URL copy
// using only the per-send credential list, before applying the metadata cap.
func debugRequestURL(u *url.URL, credentials []string, scoped bool) string {
	if u == nil || u.Opaque != "" {
		return ""
	}
	projected := *u
	projected.User = nil
	projected.Fragment, projected.RawFragment = "", ""
	if scoped {
		projected.RawQuery, projected.ForceQuery = "", false
	}
	if scopedHeaderHasExactSecret(projected.Path, credentials) {
		// Match the decoded path too, including a key containing escaped slashes.
		projected.Path = adminSafeUpstreamText(projected.Path, credentials...)
		projected.RawPath = ""
	}
	raw := xredact.TransportURL(projected.String())
	return truncateUTF8(adminSafeTransportText(raw, credentials), dbmodel.RelayLogDebugMaxHeaderValue*2)
}

// Only upstream headers take this path. Inbound text and headers remain
// available to the authorized detail reader under the existing retention policy.
func debugCredentialHeader(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "authorization", "proxy-authorization", "cookie", "set-cookie", "api-key", "apikey", "key", codexTurnStateHeader:
		return true
	}
	for _, suffix := range []string{"-authorization", "-api-key", "-apikey", "-auth", "-token", "-secret", "-password", "-credential", "-credentials"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func addDebugCredential(values []string, raw string) []string {
	if raw == "" {
		return values
	}
	values = append(values, raw)
	if scheme, value, ok := strings.Cut(raw, " "); ok &&
		(strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "Basic")) && strings.TrimSpace(value) != "" {
		values = append(values, strings.TrimSpace(value))
	}
	return values
}

// Operator-defined headers have no public/credential bit. Only known protocol
// metadata is public by default; an unrecognized subscription header is private.
func privateCustomHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "accept", "accept-encoding", "content-type", "user-agent", "anthropic-version", "anthropic-beta":
		return false
	}
	return true
}

func addHeaderCredential(values []string, name, raw string) []string {
	values = addDebugCredential(values, raw)
	switch {
	case strings.EqualFold(name, "Set-Cookie"):
		if c, err := http.ParseSetCookie(raw); err == nil {
			values = addDebugCredential(values, c.Value)
		}
	case strings.EqualFold(name, "Cookie"):
		if cookies, err := http.ParseCookie(raw); err == nil {
			for _, c := range cookies {
				values = addDebugCredential(values, c.Value)
			}
		}
	}
	return values
}

func configuredCredentials(channel *dbmodel.Channel, selected string) []string {
	values := addDebugCredential(nil, selected)
	if channel == nil {
		return values
	}
	for _, custom := range channel.CustomHeader {
		if privateCustomHeader(custom.HeaderKey) {
			values = addHeaderCredential(values, custom.HeaderKey, custom.HeaderValue)
		}
	}
	if channel.ChannelProxy != nil {
		if proxy, err := url.Parse(*channel.ChannelProxy); err == nil && proxy.User != nil {
			password, _ := proxy.User.Password()
			values = addDebugCredential(values, password)
		}
	}
	return values
}

// This observation-only list never goes back into the live request or the judge.
func attemptAuditSecrets(channel *dbmodel.Channel, selected string) []string {
	return append(configuredCredentials(channel, selected), attemptSecretValues(channel, "")...)
}

func debugChannelHeaderSecrets(channel *dbmodel.Channel, selected string) []string {
	values := configuredCredentials(channel, selected)
	if channel != nil {
		for _, key := range channel.Keys {
			values = addDebugCredential(values, key.ChannelKey)
		}
	}
	return values
}

func headerCredentials(h http.Header, values []string) []string {
	for name, entries := range h {
		if debugCredentialHeader(name) {
			for _, raw := range entries {
				values = addHeaderCredential(values, name, raw)
			}
		}
	}
	return values
}

func debugOutboundHeaders(h http.Header, secrets []string) []dbmodel.RelayLogDebugHeader {
	return debugHeaderList(h, func(name, value string) string {
		if debugCredentialHeader(name) {
			return dbmodel.RelayLogDebugHeaderHiddenTag
		}
		for _, secret := range secrets {
			if secret != "" && strings.Contains(value, secret) {
				return dbmodel.RelayLogDebugHeaderHiddenTag
			}
		}
		return value
	})
}

// Never hand a raw transport error to the process logger. Keep this dependency
// per call so a test can observe the warning without replacing a global logger.
func (ra *relayAttempt) warnTransportFailure(warnf func(string, ...any), stage string, err error) {
	warnf("%s: %s", stage, loggedFailureMessage(err, configuredCredentials(ra.channel, ra.usedKey.ChannelKey)))
}

// Project only at observation sinks. Keep the original error and unwrap chain
// for the judge, timeouts and retry decisions. Include the URL-encoded form of
// exact credentials: a value containing a literal '#' or '&' stays one value.
func loggedFailureMessage(err error, secrets []string) string {
	text := errSafeMessage(err)
	if text == "" {
		return ""
	}
	var tr *url.Error
	if errors.As(err, &tr) && tr.URL != "" {
		text = strings.ReplaceAll(text, tr.URL, xredact.TransportURL(tr.URL))
	}
	return adminSafeTransportText(text, secrets)
}

func adminSafeTransportText(text string, secrets []string) string {
	if !strings.ContainsAny(text, "%+") {
		return adminSafeUpstreamText(text, secrets...)
	}
	encoded := append([]string(nil), secrets...)
	for _, secret := range secrets {
		if escaped := url.QueryEscape(secret); escaped != secret {
			encoded = append(encoded, escaped)
		}
	}
	return adminSafeUpstreamText(text, encoded...)
}

func (m *imagesRelayMetrics) targetUpstream(channel *dbmodel.Channel, keyID int, selected string) {
	m.failureSecrets = attemptAuditSecrets(channel, selected)
	m.debug.target(channel, keyID, selected)
}

func (m *rawProtocolRelayMetrics) targetUpstream(channel *dbmodel.Channel, keyID int, selected string) {
	m.failureSecrets = attemptAuditSecrets(channel, selected)
	m.debug.target(channel, keyID, selected)
}

// MediaTaskFailureText projects an upstream failure into a persisted task
// reason. Never pass the submitted request or successful delivery payload.
func MediaTaskFailureText(channel *dbmodel.Channel, selected, reason string) string {
	if reason == "" {
		return ""
	}
	return adminSafeUpstreamText(reason, attemptAuditSecrets(channel, selected)...)
}
