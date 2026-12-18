package handlers

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"gorm.io/gorm"
)

// Runtime notifications follow a committed durable transition; they never substitute for it.
type CreativeRuntimeController interface {
	CancelItem(itemID int64)
	CancelRound(roundID string)
	Wake()
}

var creativeRuntimeState struct {
	sync.RWMutex
	ctrl CreativeRuntimeController
}

func SetCreativeRuntimeController(ctrl CreativeRuntimeController) {
	creativeRuntimeState.Lock()
	defer creativeRuntimeState.Unlock()
	creativeRuntimeState.ctrl = ctrl
}
func creativeRuntime() CreativeRuntimeController {
	creativeRuntimeState.RLock()
	defer creativeRuntimeState.RUnlock()
	return creativeRuntimeState.ctrl
}

func creativeControlError(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		status = http.StatusNotFound
	case errors.Is(err, op.ErrCreativeConflict):
		status = http.StatusConflict
	case errors.Is(err, op.ErrCreativeBudget):
		status = http.StatusTooManyRequests
	case errors.Is(err, op.ErrAuditBudgetUnavailable):
		status = http.StatusServiceUnavailable
	}
	resp.Error(c, status, err.Error())
}

// Keep an ID-only runtime cancellation from overtaking a redraw committed by another local HTTP request.
var creativeControlNotifyMu sync.Mutex

func creativeControl(action string, item bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var guard op.CreativeGuard
		if err := c.ShouldBindJSON(&guard); err != nil {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
			return
		}
		var id int64
		if item {
			var ok bool
			id, ok = creativeIDParam(c)
			if !ok {
				return
			}
		}
		round := c.Param("round")
		creativeControlNotifyMu.Lock()
		defer creativeControlNotifyMu.Unlock()
		result, err := op.ModelAuditCreativeControl(c.Request.Context(), round, id, action, guard, time.Now())
		if err != nil {
			creativeControlError(c, err)
			return
		}
		if ctrl := creativeRuntime(); ctrl != nil {
			switch {
			case action == "cancel" && item:
				ctrl.CancelItem(id)
			case action == "cancel":
				ctrl.CancelRound(round)
			case action == "retry" || action == "retry-failed" || action == "resume":
				ctrl.Wake()
			}
		}
		resp.Success(c, result)
	}
}
