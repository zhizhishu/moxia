package handlers

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
)

func registerInterventionRoutes() {
	router.NewGroupRouter("/api/v1/intervention").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(listInterventions),
		).
		AddRoute(
			router.NewRoute("/:id", http.MethodGet).
				Handle(getIntervention),
		).
		AddRoute(
			router.NewRoute("/:id/retry", http.MethodPost).
				Handle(retryIntervention),
		).
		AddRoute(
			router.NewRoute("/:id/abort", http.MethodPost).
				Handle(abortIntervention),
		)
}

// listInterventions returns every request currently held for operator review.
func listInterventions(c *gin.Context) {
	resp.Success(c, intervention.ListContext(c.Request.Context()))
}

func getIntervention(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	snapshot, ok := intervention.GetContext(c.Request.Context(), id)
	if !ok {
		resp.Error(c, http.StatusNotFound, "intervention not found")
		return
	}
	resp.Success(c, snapshot)
}

type interventionRetryRequest struct {
	ChannelID int    `json:"channel_id"`
	KeyID     int    `json:"key_id"`
	ModelName string `json:"model_name"`
}

// retryIntervention releases a held request against an operator-chosen channel. The
// relay goroutine is still blocked on its wait, so it picks the decision up and runs
// one more attempt before responding to the client.
func retryIntervention(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	var request interventionRetryRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	if request.ChannelID <= 0 {
		resp.Error(c, http.StatusBadRequest, "channel_id is required")
		return
	}
	if request.KeyID <= 0 {
		resp.Error(c, http.StatusBadRequest, "key_id is required")
		return
	}
	snapshot, ok := intervention.GetContext(c.Request.Context(), id)
	if !ok {
		// Also covers a request that timed out or whose client disconnected while the
		// operator was deciding: the entry is gone either way.
		resp.Error(c, http.StatusNotFound, "intervention not found or already resolved")
		return
	}
	// The snapshot was just projected from the server's frozen origin using current
	// authorization. Never accept client-supplied owner, plan, or candidate lists.
	if snapshot.ScopeError != nil {
		if errors.Is(snapshot.ScopeError, op.ErrInterventionRevoked) {
			reject := stopRevokedRescue(snapshot.ID)
			resp.Error(c, reject.status, reject.message)
		} else {
			resp.Error(c, http.StatusServiceUnavailable, "cannot verify rescue candidates")
		}
		return
	}
	modelName, ok := intervention.MatchCandidate(snapshot.AllowedChannels, request.ChannelID, request.KeyID, request.ModelName)
	if !ok {
		resp.Error(c, http.StatusBadRequest, "channel, key or model is outside the origin scope")
		return
	}
	err := intervention.Resolve(id, intervention.Resolution{
		Action: intervention.ActionRetryChannel, ChannelID: request.ChannelID, KeyID: request.KeyID,
		ModelName: modelName, ModelFromPlan: true,
	})
	if err != nil {
		writeInterventionResolveError(c, err)
		return
	}
	resp.Success(c, nil)
}

type interventionReject struct {
	status  int
	message string
}

// stopRevokedRescue 把排队中的救援按 abort 收尾（relay 侧随后用统一失败终态收口），
// 然后返回 409：撤权不是「换一个更宽的档」的许可，重试请求本身也不该被接受。
func stopRevokedRescue(id string) *interventionReject {
	// 这里失败只可能是「已经被别的操作员决议」或「已经超时」：两种情况下这条救援
	// 都不再可继续，照样按撤权拒绝即可。
	_ = intervention.Resolve(id, intervention.Resolution{Action: intervention.ActionAbort})
	return &interventionReject{status: http.StatusConflict, message: "origin access plan revoked; rescue stopped"}
}

// abortIntervention gives up on a held request so the original upstream error reaches
// the client after all.
func abortIntervention(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if err := intervention.Resolve(id, intervention.Resolution{Action: intervention.ActionAbort}); err != nil {
		writeInterventionResolveError(c, err)
		return
	}
	resp.Success(c, nil)
}

func writeInterventionResolveError(c *gin.Context, err error) {
	if errors.Is(err, intervention.ErrNotFound) {
		// Also covers a request that timed out or whose client disconnected while the
		// operator was deciding: the entry is gone either way.
		resp.Error(c, http.StatusNotFound, "intervention not found or already resolved")
		return
	}
	resp.Error(c, http.StatusInternalServerError, err.Error())
}
