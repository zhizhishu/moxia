package modeltest

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/relay"
)

// relaySenderFailureStatus prefers the real upstream HTTP status carried by the
// same relay failure over the unified public projection (which turns upstream
// failures into a generic 503). No structured status means local/gate/projected
// status stays authoritative.
func relaySenderFailureStatus(c *gin.Context, projected int) int {
	if status := relay.InternalTestUpstreamStatus(c); status >= http.StatusBadRequest && status < 600 {
		return status
	}
	return projected
}
