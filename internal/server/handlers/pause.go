package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/account"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

type userPauseCreateResponse struct {
	model.UserPauseView
	TerminatedRequests int `json:"terminated_requests"`
}

func pauseAdmin(c *gin.Context) (model.User, bool) {
	user, ok := middleware.CurrentUser(c)
	if !ok || !user.IsAdmin() {
		resp.Error(c, http.StatusForbidden, "admin permission required")
		return model.User{}, false
	}
	return user, true
}

func pauseError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, op.ErrUserPauseInvalid):
		resp.Error(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, op.ErrUserPauseNotFound), errors.Is(err, op.ErrUserPauseUserNotFound):
		resp.Error(c, http.StatusNotFound, err.Error())
	default:
		resp.Error(c, http.StatusInternalServerError, "failed to update user pause")
	}
}

func createUserPause(c *gin.Context) {
	actor, ok := pauseAdmin(c)
	if !ok {
		return
	}
	var req model.UserPauseCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	view, err := account.PauseUser(c.Request.Context(), req, actor.ID, actor.Username)
	if err != nil {
		pauseError(c, err)
		return
	}
	terminated := 0
	// Default terminates matching in-flight requests. A future scheduled start
	// cannot cancel them now; new attempts are blocked once the pause is active.
	if !req.KeepInflight && view.ActiveAt(time.Now().Unix()) {
		sessionKey := ""
		if view.Scope == model.UserPauseScopeSession {
			sessionKey = view.SessionKey
		}
		terminated = relay.CancelPausedRequests(view.UserID, sessionKey)
	}
	resp.Success(c, userPauseCreateResponse{UserPauseView: view, TerminatedRequests: terminated})
}

func resumeUserPause(c *gin.Context) {
	actor, ok := pauseAdmin(c)
	if !ok {
		return
	}
	var req model.UserPauseResumeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	result, err := account.ResumePause(c.Request.Context(), req, actor.ID, actor.Username)
	if err != nil {
		pauseError(c, err)
		return
	}
	// Resume only lifts the overlay and records the operator; rejected requests
	// are never replayed and no in-flight state is resurrected.
	resp.Success(c, result)
}

func listUserPauses(c *gin.Context) {
	if _, ok := pauseAdmin(c); !ok {
		return
	}
	userID := 0
	if raw := strings.TrimSpace(c.Query("user_id")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			resp.Error(c, http.StatusBadRequest, "invalid user id")
			return
		}
		userID = parsed
	}
	includeHistory := false
	if raw := strings.TrimSpace(c.Query("include_history")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, "invalid include_history")
			return
		}
		includeHistory = parsed
	}
	views, err := account.ListPauses(c.Request.Context(), userID, includeHistory)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "failed to list user pauses")
		return
	}
	resp.Success(c, views)
}
