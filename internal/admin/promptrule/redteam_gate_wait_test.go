package promptrule

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

func TestRedTeamGateWaitRequiresRoom(t *testing.T) {
	for _, tc := range []struct {
		name    string
		release bool
	}{
		{name: "busy through deadline"},
		{name: "released after two backoffs", release: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				balancer.ResetChannelGates()
				defer balancer.ResetChannelGates()
				channel := model.Channel{ID: 17, MaxConcurrent: 1}
				ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
				defer cancel()
				ticket, reason := balancer.AdmitChannelGate(ctx, channel.ID, 1, 0, 0, 0, 0, nil)
				if ticket == nil || reason != "" {
					t.Fatalf("occupy gate: %q", reason)
				}
				defer ticket.Release()
				if tc.release {
					timer := time.AfterFunc(2500*time.Millisecond, ticket.Release)
					defer timer.Stop()
				}

				if ready := waitForRedTeamGateRoom(ctx, channel); ready != tc.release {
					t.Fatalf("room = %t, want %t", ready, tc.release)
				}
				if !tc.release && ctx.Err() != context.DeadlineExceeded {
					t.Fatalf("still full: context = %v, want deadline exceeded", ctx.Err())
				}
				// Readiness must neither claim a second slot nor consume RPM.
				if tc.release && (ctx.Err() != nil || balancer.ChannelGateCurrentRPM(channel.ID) != 0) {
					t.Fatalf("after release: context = %v, RPM = %d", ctx.Err(), balancer.ChannelGateCurrentRPM(channel.ID))
				}
			})
		})
	}
}
