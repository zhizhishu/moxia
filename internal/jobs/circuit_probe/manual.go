package circuit_probe

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

var ErrChannelNotFound = errors.New("channel not found")

type ManualRequest struct {
	ID         int     `json:"id"`
	KeyID      int     `json:"key_id"`
	Model      string  `json:"model"`
	Endpoint   *string `json:"endpoint"`
	Capability string  `json:"capability"`
}

type StartResponse struct {
	State            string `json:"state"`
	NextInSeconds    int    `json:"next_in_seconds"`
	RemainingSeconds *int   `json:"remaining_seconds,omitempty"`
}

func rejectionResponse(rejection balancer.CircuitProbeRejection) StartResponse {
	state := rejection.State
	if state == "" {
		state = balancer.CircuitProbeStateDisabled
	}
	remaining := rejection.RemainingSeconds
	return StartResponse{State: state, RemainingSeconds: &remaining}
}

// StartManual only queues work. Manual probes bypass automatic switches/jitter,
// not scope/key/model eligibility, budgets, upstream waits or lane admission.
func (s *Service) StartManual(ctx context.Context, request ManualRequest) (StartResponse, error) {
	request.Model = strings.TrimSpace(request.Model)
	channel, err := op.ChannelGet(request.ID, ctx)
	if err != nil || channel == nil {
		return StartResponse{}, ErrChannelNotFound
	}
	if remaining, cause := balancer.CircuitProbeWaitRemaining(channel.ID, request.KeyID, request.Model); remaining > 0 {
		log.Debugf("circuit probe manual start deferred: channel=%d key=%d model=%s cause=%s remaining=%s",
			channel.ID, request.KeyID, request.Model, cause, remaining)
		return rejectionResponse(balancer.CircuitProbeRejection{
			State:            balancer.CircuitProbeStateWaitUpstream,
			RemainingSeconds: int((remaining + time.Second - 1) / time.Second),
		}), nil
	}
	targets := targets(*channel, request.KeyID, request.Model)
	if request.Endpoint != nil {
		endpoint := strings.TrimSpace(*request.Endpoint)
		capability := strings.TrimSpace(request.Capability)
		exact := targets[:0]
		for _, target := range targets {
			if target.Endpoint == endpoint && target.Capability == capability {
				exact = append(exact, target)
			}
		}
		targets = exact
	}
	if len(targets) != 1 {
		return rejectionResponse(balancer.CircuitProbeRejection{State: balancer.CircuitProbeStateDisabled}), nil
	}
	target := targets[0]
	if rejection, ok := balancer.CircuitProbeAdmission(time.Now(), target, true); !ok {
		return rejectionResponse(rejection), nil
	}
	if !balancer.QueueManualCircuitProbe(target) {
		return rejectionResponse(balancer.CircuitProbeRejection{State: balancer.CircuitProbeStateDisabled}), nil
	}
	if target.Diagnostic {
		balancer.ConsumeRecentFaultReset(target.ChannelID)
	}
	s.Wake()
	return StartResponse{State: balancer.CircuitProbeStateScheduled}, nil
}
