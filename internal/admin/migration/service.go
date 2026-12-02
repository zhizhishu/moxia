// Package migration exposes administrator migration orchestration without HTTP binding.
package migration

import (
	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/migration/newapi"
)

// Aliases preserve the shared core's request and snapshot contracts.
type JobStartRequest = newapi.JobStartRequest
type JobSnapshot = newapi.JobSnapshot

// Service owns the long-lived job manager; the shared core owns job execution.
type Service struct {
	jobs *newapi.JobManager
}

func New() *Service {
	return &Service{jobs: newapi.NewJobManager()}
}

func (s *Service) Start(request JobStartRequest) (JobSnapshot, error) {
	return s.jobs.Start(request, db.GetDB())
}

func (s *Service) List() []JobSnapshot {
	return s.jobs.List()
}

func (s *Service) Get(id string) (JobSnapshot, bool) {
	return s.jobs.Get(id)
}

func (s *Service) Cancel(id string) (JobSnapshot, error) {
	return s.jobs.Cancel(id)
}
