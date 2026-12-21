package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

const (
	corsExposeHeaders  = "Content-Disposition, Mcp-Session-Id, MCP-Protocol-Version"
	corsAllowMethods   = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	corsDefaultHeaders = "Accept, Authorization, Content-Type, Mcp-Session-Id, MCP-Protocol-Version"
)

func corsOriginSetting() string {
	allowed, _ := op.SettingGetString(model.SettingKeyCORSAllowOrigins)
	return strings.TrimSpace(allowed)
}

// IsAllowedCORSOrigin grants credentialed access only to explicit HTTP(S) origins.
func IsAllowedCORSOrigin(origin string) bool {
	return matchesCORSOrigin(corsOriginSetting(), origin)
}

func matchesCORSOrigin(allowed, origin string) bool {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if allowed == "" || allowed == "*" || origin == "" || origin == "null" || strings.ContainsAny(origin, "?#") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" || u.User != nil || u.Path != "" || u.Opaque != "" {
		return false
	}
	for _, entry := range strings.Split(allowed, ",") {
		entry = strings.TrimRight(strings.TrimSpace(entry), "/")
		if entry != "" && entry != "*" && (strings.EqualFold(entry, origin) || strings.EqualFold(entry, u.Host)) {
			return true
		}
	}
	return false
}

func Cors() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == "" {
			c.Next()
			return
		}
		applyCORS(c, corsOriginSetting(), origin)
	}
}

func applyCORS(c *gin.Context, allowed, origin string) {
	if allowed == "" {
		c.Next()
		return
	}
	h := c.Writer.Header()
	fallbackHeaders := "*"
	if allowed == "*" {
		h.Set("Access-Control-Allow-Origin", "*")
		h.Del("Access-Control-Allow-Credentials")
	} else {
		h.Add("Vary", "Origin")
		if !matchesCORSOrigin(allowed, origin) {
			c.Next()
			return
		}
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Allow-Credentials", "true")
		fallbackHeaders = corsDefaultHeaders
	}
	h.Set("Access-Control-Expose-Headers", corsExposeHeaders)
	if c.Request.Method != http.MethodOptions || c.GetHeader("Access-Control-Request-Method") == "" {
		c.Next()
		return
	}
	h.Add("Vary", "Access-Control-Request-Method")
	h.Add("Vary", "Access-Control-Request-Headers")
	headers := c.GetHeader("Access-Control-Request-Headers")
	if headers == "" {
		headers = fallbackHeaders
	}
	h.Set("Access-Control-Allow-Methods", corsAllowMethods)
	h.Set("Access-Control-Allow-Headers", headers)
	h.Set("Access-Control-Max-Age", "43200")
	c.AbortWithStatus(http.StatusNoContent)
}
