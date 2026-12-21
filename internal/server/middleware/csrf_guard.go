package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

func effectiveRequestHost(c *gin.Context) string {
	host := c.Request.Host
	if PeerIsTrustedProxy(c) {
		first, _, _ := strings.Cut(c.GetHeader("X-Forwarded-Host"), ",")
		if forwarded := strings.TrimSpace(first); forwarded != "" {
			host = forwarded
		}
	}
	return strings.ToLower(strings.TrimSpace(host))
}

// VerifyCookieCSRF checks browser provenance only for ambient credentials.
func VerifyCookieCSRF(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	switch c.Request.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	headers := c.Request.Header
	for _, name := range []string{"Origin", "Referer", "Sec-Fetch-Site"} {
		if len(headers.Values(name)) > 1 {
			return false
		}
	}
	return cookieWriteAllowed(effectiveRequestHost(c), IsHTTPSRequest(c), headers, IsAllowedCORSOrigin)
}

func cookieWriteAllowed(host string, secure bool, h http.Header, allowOrigin func(string) bool) bool {
	site := strings.ToLower(strings.TrimSpace(h.Get("Sec-Fetch-Site")))
	foreign := site == "cross-site" || site == "same-site"
	origin := strings.TrimSpace(h.Get("Origin"))
	if origin != "" {
		u, ok := cookieHTTPSource(origin)
		if !ok || u.Path != "" || u.ForceQuery || u.RawQuery != "" ||
			strings.ContainsAny(origin, "#,") {
			return false
		}
		return allowOrigin(origin) || (!foreign && cookieSameHost(u, host, secure))
	}
	if foreign {
		return false // A Referer is not the explicit allowlisted Origin required here.
	}
	if site == "same-origin" {
		return true
	}
	ref, ok := cookieHTTPSource(strings.TrimSpace(h.Get("Referer")))
	if !ok {
		return false
	}
	return allowOrigin(ref.Scheme+"://"+ref.Host) || cookieSameHost(ref, host, secure)
}

func cookieHTTPSource(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	return u, err == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.User == nil && u.Hostname() != "" && u.Fragment == ""
}

func cookieSameHost(u *url.URL, host string, secure bool) bool {
	return strings.EqualFold(u.Host, host) && (!secure || u.Scheme == "https")
}
