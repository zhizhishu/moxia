package model

import (
	"strconv"
	"strings"
)

// 普通用户可见的错误投影（权限分层日志的纯函数层，无 DB/IO）。
//
// 管理员日志保留全部真相：error_status 是最后一次上游真实状态码（例如 429），
// error_strategy 里带着当时的分类与投放口径。普通用户只该看到「统一公开值」：
// 上游类失败一律 503 / service_unavailable，客户端自己的错误（参数、上下文超长、
// 内容政策、本网关鉴权/限额）照实保留——那些不是上游信息。
//
// 为什么不在展示端判：list / detail / export / 缓存 / 实时流是多个出口，任何一处
// 「忘了转」就是把上游状态码漏给普通用户。判定必须落在写日志那一刻并固化进已有
// error_strategy 文本（0 迁移、0 新列），之后所有读出口只读同一份结论。
const (
	// RelayLogPublicErrorStatusUnavailable 是上游类失败对普通用户的状态码。
	RelayLogPublicErrorStatusUnavailable = 503
	// RelayLogPublicErrorCodeUnavailable 是上游类失败对普通用户的错误码。
	RelayLogPublicErrorCodeUnavailable = "service_unavailable"
)

const (
	relayLogPublicStatusMarker = "public_status="
	relayLogPublicCodeMarker   = "public_code="
)

// RelayLogStrategyWithPublicError 把「客户端可见的错误投影」追加到管理员的
// error_strategy 串上。status<=0 时不写（没有可投影的终态），保持原串不变。
//
// 追加而不是新列：error_strategy 本来就是分号分隔的内部标记串（前端只读 reason=），
// 往后加两段既不动 schema、也不动已有行的读法。
func RelayLogStrategyWithPublicError(strategy string, status int, code string) string {
	if status <= 0 || strings.TrimSpace(code) == "" {
		return strategy
	}
	out := strings.TrimSpace(strategy)
	if out != "" {
		out += ";"
	}
	return out + relayLogPublicStatusMarker + strconv.Itoa(status) + ";" + relayLogPublicCodeMarker + code
}

// RelayLogPublicError 返回这一行对普通用户可见的 (error_status, error_code)。
//
// 优先读写入时固化的 public_* 标记；没有标记的是本改动之前的历史行（也可能是
// 上游从未触达的本地拒绝行），保守处理：只有确认属于客户端自身请求问题的
// 400/413/422 才照实显示，其余一律统一值——历史行没有可验证来源，宁可少说
// 也不能把上游的 401/403/404/429/5xx 漏出去。
func RelayLogPublicError(strategy string, rawStatus int, rawCode string) (int, string) {
	status, code := 0, ""
	for _, part := range strings.Split(strategy, ";") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, relayLogPublicStatusMarker):
			if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(part, relayLogPublicStatusMarker))); err == nil && n >= 400 && n < 600 {
				status = n
			}
		case strings.HasPrefix(part, relayLogPublicCodeMarker):
			code = strings.TrimSpace(strings.TrimPrefix(part, relayLogPublicCodeMarker))
		}
	}
	if status > 0 {
		if code == "" {
			code = rawCode
		}
		return status, code
	}
	if rawStatus == 400 || rawStatus == 413 || rawStatus == 422 {
		return rawStatus, rawCode
	}
	return RelayLogPublicErrorStatusUnavailable, RelayLogPublicErrorCodeUnavailable
}
