package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/jobs/circuit_probe"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/server/router"
)

// Production HTTP and manager share the jobs-owned default instance.
var circuitProbeService = circuit_probe.DefaultService()

func registerCircuitProbeRoutes() {
	router.NewGroupRouter("/api/v1/channel").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(
			router.NewRoute("/probe", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(startChannelProbe),
		).
		AddRoute(
			router.NewRoute("/probes/:id", http.MethodGet).
				Handle(getChannelProbe),
		).
		AddRoute(
			router.NewRoute("/probe-stats", http.MethodGet).
				Handle(getChannelProbeStats),
		)
}

// Kept for channel.go's existing HTTP composition call.
func channelCircuitsWithProbe(channelID int) []circuit_probe.CircuitView {
	return circuitProbeService.Circuits(channelID)
}

func getChannelProbe(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	resp.Success(c, circuitProbeService.Detail(c.Request.Context(), id))
}

func getChannelProbeStats(c *gin.Context) {
	resp.Success(c, circuitProbeService.Stats(c.Request.Context()))
}

func startChannelProbe(c *gin.Context) {
	var request circuit_probe.ManualRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	request.Model = strings.TrimSpace(request.Model)
	if request.ID <= 0 || request.KeyID <= 0 || request.Model == "" {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	result, err := circuitProbeService.StartManual(c.Request.Context(), request)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, result)
}
