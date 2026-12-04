package requestaudit

import (
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

// upstream_url.go — decisions / moderations 的上游地址拼装。
//
// 渠道 base_url 是运维手填的，实际会出现这些形状：服务根、…/v1、带尾斜杠、带查询串
// （有些网关把版本钉在 query 里），以及把完整端点抄进 base 的写法
// （…/v1/chat/completions、…/v1/responses、…/v1/systemone、…/v1/decisions、
// …/v1/moderations）。拼装统一交给 internal/utils/xurl 的既有助手（本 lane 只读该
// 包，不修改它）：JoinOpenAIPath 负责 /v1 去重与已知端点尾巴裁剪，JoinPath 负责同端点
// 幂等。xurl 的裁剪表里没有 /v1/decisions（也不能改它），所以这里先用
// TrimPathSuffixes 做一次已知审计端点尾巴裁剪，再交给 JoinOpenAIPath；前缀
// （…/api/paas/v4、/openai/v1）与查询串原样保留。
//
// 错误一律用固定文案：base_url 是运维输入，可能带 userinfo 或 query 里的 key，而这些
// 错误会进日志与审查记录，绝不能回显原值。

var (
	errAuditBaseURLEmpty    = errors.New("request audit channel base URL is empty")
	errAuditBaseURLUnusable = errors.New("request audit channel base URL is not a usable absolute http(s) URL")
)

// auditEndpointSuffixes 是会被当作「完整端点」裁掉的尾巴。与 xurl.JoinOpenAIPath
// 内部的裁剪表同形，另补 decisions（xurl 只读，不能加进那张表）。表内顺序只影响
// 「/v1/decisions 先整段裁掉」这种事，和 xurl 的注释口径一致。
var auditEndpointSuffixes = []string{
	"/v1/chat/completions", "/chat/completions",
	"/v1/responses", "/responses",
	"/v1/systemone", "/systemone",
	"/v1/decisions", "/decisions",
	"/v1/moderations", "/moderations",
}

// auditEndpointURL 把审查端点接到渠道 base_url 上。endpoint 是本包固定常量
// （"/v1/decisions" 或 "/v1/moderations"），不是用户输入。
func auditEndpointURL(baseURL, endpoint string) (string, error) {
	trimmed := strings.TrimSpace(baseURL)
	if trimmed == "" {
		return "", errAuditBaseURLEmpty
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !parsed.IsAbs() || parsed.Hostname() == "" {
		return "", errAuditBaseURLUnusable
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return "", errAuditBaseURLUnusable
	}
	// net/url 只校验端口是数字，不校验范围；越界端口到 dial 才报错，错误文本不好控。
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return "", errAuditBaseURLUnusable
		}
	}
	// xurl 的错误文本会带上原值（url.Parse 的报错形态），一律换成固定文案。
	trimmedBase, err := xurl.TrimPathSuffixes(trimmed, auditEndpointSuffixes...)
	if err != nil {
		return "", errAuditBaseURLUnusable
	}
	joined, err := xurl.JoinOpenAIPath(trimmedBase, endpoint)
	if err != nil {
		return "", errAuditBaseURLUnusable
	}
	return joined, nil
}

// NormalizeAuditBaseURL returns the base URL audit endpoints are joined on. A type-6
// custom channel stores a final request URL (…/chat/completions), so only its
// same-origin root is usable (query preserved, userinfo dropped). A value the
// derivation rejects is returned unchanged: auditEndpointURL then rejects it with
// the same fixed, non-echoing error.
func NormalizeAuditBaseURL(baseURL string, customChannel bool) string {
	if !customChannel {
		return baseURL
	}
	normalized, err := xurl.CustomChannelBaseURL(baseURL)
	if err != nil {
		return baseURL
	}
	return normalized
}
