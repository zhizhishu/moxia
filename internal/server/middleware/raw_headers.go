package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/requestctx"
	"github.com/zhizhishu/moxia/internal/telemetry"
)

// RawHeaderNames bridges the inbound listener's raw header-name order/casing
// (telemetry records it before net/http canonicalises the map) into the request
// context consumed by the relay's never-mode Responses passthrough. It is
// read-only: without a listener recorder it is a no-op and never alters bytes.
func RawHeaderNames() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c != nil && c.Request != nil {
			if names, ok := telemetry.RawHeaderNames(c.Request); ok {
				c.Request = c.Request.WithContext(requestctx.WithRawHeaderNames(c.Request.Context(), names))
			}
		}
		c.Next()
	}
}
