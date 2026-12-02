// Package model_audit owns the serial audit queue and its execution lifecycle.
// Data-only queue operations remain in op to avoid the modeltest/client/op cycle.
package model_audit

import (
	"context"
	"time"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

const (
	auditQueuePollInterval = 3 * time.Second
	auditReclaimInterval   = 30 * time.Second
)

// Dependencies permits per-worker test senders/waits without mutable production globals.
// Nil fields use the production relay sender and channel gate wait policy.
type Dependencies struct {
	HlwyNewSender    func(model.Channel, string, string) (modelverify.Sender, error)
	HlwyGateBusyWait func(channelID, rpmLimit int) time.Duration
}

type Worker struct{ deps Dependencies }

func New(deps Dependencies) *Worker {
	if deps.HlwyNewSender == nil {
		deps.HlwyNewSender = NewHlwySender
	}
	if deps.HlwyGateBusyWait == nil {
		deps.HlwyGateBusyWait = HlwyGateBusyWait
	}
	return &Worker{deps: deps}
}

// Run blocks until cancellation and joins all lease heartbeats before returning.
// The lifecycle owner must start exactly one queue consumer and join this call.
func Run(ctx context.Context) { New(Dependencies{}).Run(ctx) }

func (w *Worker) Run(ctx context.Context) {
	log.Debugf("model audit queue started")
	defer log.Debugf("model audit queue stopped")
	ticker := time.NewTicker(auditQueuePollInterval)
	defer ticker.Stop()
	reclaim := time.NewTicker(auditReclaimInterval)
	defer reclaim.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			w.tick(ctx)
		case <-reclaim.C:
			if ctx.Err() != nil {
				return
			}
			if n := op.AuditReclaimExpired(ctx, 50); n > 0 {
				log.Warnf("model audit reclaimed %d expired running result(s)", n)
			}
		}
	}
}

// Pending reports only due pending audit work, not rows waiting for backoff.
// A read failure returns false, matching the queue's retry-on-next-poll policy.
func Pending(ctx context.Context) bool {
	var res model.ModelAuditResult
	return due(ctx).Select("id").Order("id ASC").First(&res).Error == nil
}

func (w *Worker) tick(ctx context.Context) {
	var res model.ModelAuditResult
	if due(ctx).Order("id ASC").First(&res).Error != nil {
		return
	}
	w.RunOne(ctx, &res)
}
