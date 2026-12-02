package handlers

import (
	"context"

	"github.com/zhizhishu/octopus/internal/jobs/circuit_probe"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
)

// Moved-symbol compatibility only: preserve existing assertions and fixtures.
type channelProbeStartResponse = circuit_probe.StartResponse

const (
	defaultCircuitProbeDailyCap        = circuit_probe.DefaultDailyCap
	defaultCircuitProbeChannelDailyCap = circuit_probe.DefaultChannelDailyCap
	defaultCircuitProbeMaxStreak       = circuit_probe.DefaultMaxStreak
)

var circuitProbeWake = make(chan struct{}, 1)

func init() {
	circuitProbeService = circuit_probe.New(circuitProbeWake)
}

func circuitProbeConfig() balancer.CircuitProbeConfig { return circuit_probe.Config() }

func circuitProbeCallbacks() balancer.CircuitProbeCallbacks {
	return circuitProbeService.Callbacks(context.Background())
}

func resolveCircuitProbeTarget(t balancer.CircuitProbeTarget) (balancer.CircuitProbeRoute, bool) {
	return circuit_probe.ResolveTarget(context.Background(), t)
}

func circuitProbeServesModel(ch model.Channel, upstreamModel string) bool {
	return circuit_probe.ServesModel(ch, upstreamModel)
}

func circuitProbeChannelEnabled(id int) bool {
	return circuit_probe.ChannelEnabled(context.Background(), id)
}

func circuitProbeChannelProbeOverrides(id int) balancer.CircuitProbeChannelOverrides {
	return circuit_probe.ChannelProbeOverrides(context.Background(), id)
}

func circuitProbeChannelDailyCap(id, globalCap int) int {
	return circuit_probe.ChannelDailyCap(context.Background(), id, globalCap)
}
