package handlers

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
)

func registerMcpRoutes() {
	router.NewGroupRouter("/api/v1/mcp").Use(middleware.Auth()).AddRoute(
		router.NewRoute("/stats", http.MethodGet).Handle(getMCPStats),
	)
}

func getMCPStats(c *gin.Context) {
	days, err := strconv.Atoi(c.DefaultQuery("days", "7"))
	if err != nil || (days != 1 && days != 7 && days != 30) {
		resp.Error(c, http.StatusBadRequest, "days must be 1, 7 or 30")
		return
	}
	user, ok := middleware.CurrentUser(c)
	if !ok || user.ID <= 0 {
		resp.Error(c, http.StatusUnauthorized, "unauthorized")
		return
	}
	stats, err := op.MCPStatsGet(c.Request.Context(), user, days)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "failed to read MCP statistics")
		return
	}
	resp.Success(c, stats)
}
