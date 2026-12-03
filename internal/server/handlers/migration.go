package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/admin/migration"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/server/router"
)

var newAPIMigrationJobs = migration.New()

func registerMigrationRoutes() {
	router.NewGroupRouter("/api/v1/migration/newapi").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		Use(middleware.RequireJSON()).
		AddRoute(
			router.NewRoute("/jobs", http.MethodPost).
				Handle(startNewAPIMigrationJob),
		).
		AddRoute(
			router.NewRoute("/jobs", http.MethodGet).
				Handle(listNewAPIMigrationJobs),
		).
		AddRoute(
			router.NewRoute("/jobs/:id", http.MethodGet).
				Handle(getNewAPIMigrationJob),
		).
		AddRoute(
			router.NewRoute("/jobs/:id/cancel", http.MethodPost).
				Handle(cancelNewAPIMigrationJob),
		)
}

func startNewAPIMigrationJob(c *gin.Context) {
	var request migration.JobStartRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	job, err := newAPIMigrationJobs.Start(request)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, job)
}

func listNewAPIMigrationJobs(c *gin.Context) {
	resp.Success(c, newAPIMigrationJobs.List())
}

func getNewAPIMigrationJob(c *gin.Context) {
	job, ok := newAPIMigrationJobs.Get(c.Param("id"))
	if !ok {
		resp.Error(c, http.StatusNotFound, "migration job not found")
		return
	}
	resp.Success(c, job)
}

func cancelNewAPIMigrationJob(c *gin.Context) {
	job, err := newAPIMigrationJobs.Cancel(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusNotFound, err.Error())
		return
	}
	resp.Success(c, job)
}
