// Package requestctx owns values shared by authentication and relay routing.
package requestctx

import (
	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
)

const AccessPlanResolutionContextKey = "request_limit_access_plan"

// AccessPlanResolution preserves the single authorization/counting/routing result.
type AccessPlanResolution struct {
	APIKeyID int
	OwnerID  int
	PlanID   int
	Plan     *model.AccessPlan
	Err      error
}

func AccessPlanResolutionOf(c *gin.Context) (AccessPlanResolution, bool) {
	if c == nil {
		return AccessPlanResolution{}, false
	}
	value, ok := c.Get(AccessPlanResolutionContextKey)
	if !ok {
		return AccessPlanResolution{}, false
	}
	resolution, ok := value.(AccessPlanResolution)
	return resolution, ok
}
