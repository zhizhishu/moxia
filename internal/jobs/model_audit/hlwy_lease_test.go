package model_audit

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"gorm.io/gorm"
)

func TestHlwyRenewalCancellationIsNotOwnershipLoss(t *testing.T) {
	baseCtx := auditTestDB(t)
	job := model.ModelAuditJob{Status: model.AuditJobRunning}
	if err := db.GetDB().Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	until := op.AuditLeaseUntil(time.Now())
	row := model.ModelAuditResult{JobID: job.ID, Status: model.AuditResultRunning, Attempt: 1, NextRetryAt: &until}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	claim := op.HlwyClaim{ResultID: row.ID, JobID: job.ID, Attempt: 1}
	if hlwyLeaseOwnershipLost(baseCtx, claim, op.AuditLeaseUntil(time.Now())) {
		t.Fatal("live lease falsely lost")
	}
	wrongOwner := claim
	wrongOwner.Attempt++
	if !hlwyLeaseOwnershipLost(baseCtx, wrongOwner, op.AuditLeaseUntil(time.Now())) {
		t.Fatal("real attempt ownership loss was not fenced")
	}

	ctx, cancel := context.WithCancel(baseCtx)
	defer cancel()
	var canceledInRenewal atomic.Bool
	const callback = "hlwy_cancel_during_renewal"
	if err := db.GetDB().Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "model_audit_results" {
			canceledInRenewal.Store(true)
			cancel() // Renewal already chose ticker; shutdown arrives inside its DB write.
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.GetDB().Callback().Update().Remove(callback) }()
	if hlwyLeaseOwnershipLost(ctx, claim, op.AuditLeaseUntil(time.Now())) {
		t.Fatal("shutdown's canceled renewal bypassed finish/summary as ownership loss")
	}
	if !canceledInRenewal.Load() || ctx.Err() == nil {
		t.Fatal("renewal/cancellation race not exercised")
	}
}
