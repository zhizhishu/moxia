package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"gorm.io/gorm"
)

// updateAccessPlanMemberChannels: 管理员逐档勾选成员渠道，整表替换这一档的成员集合。
// channel_ids 省略 / null 一律 400（与显式 [] 清空区分开）；成员与目标行怎么收敛由 op 决定。
func updateAccessPlanMemberChannels(c *gin.Context) {
	var req struct {
		AccessPlanID int   `json:"access_plan_id"`
		ChannelIDs   []int `json:"channel_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if req.AccessPlanID <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if req.ChannelIDs == nil {
		resp.Error(c, http.StatusBadRequest, "channel_ids is required")
		return
	}
	plan, err := op.AccessPlanUpdateMemberChannels(req.AccessPlanID, req.ChannelIDs, c.Request.Context())
	if err != nil {
		switch {
		case errors.Is(err, op.ErrInvalidAccessPlanMemberChannels):
			resp.Error(c, http.StatusBadRequest, err.Error())
		case errors.Is(err, gorm.ErrRecordNotFound):
			resp.Error(c, http.StatusNotFound, err.Error())
		default:
			resp.Error(c, http.StatusInternalServerError, err.Error())
		}
		return
	}
	resp.Success(c, plan)
}
