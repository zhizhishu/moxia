package circuit_probe

import (
	"context"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modeltest"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// ResolveTarget validates the exact circuit scope, enabled channel/key and
// configured upstream model. ProbeModel changes only what is sent, not identity.
func ResolveTarget(ctx context.Context, target balancer.CircuitProbeTarget) (balancer.CircuitProbeRoute, bool) {
	probeModel := strings.TrimSpace(target.Model)
	if target.ChannelID <= 0 || target.KeyID <= 0 || probeModel == "" {
		return balancer.CircuitProbeRoute{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	channel, err := op.ChannelGet(target.ChannelID, ctx)
	if err != nil || channel == nil || !channel.Enabled {
		return balancer.CircuitProbeRoute{}, false
	}
	if _, ok := probeKey(*channel, target.KeyID); !ok {
		return balancer.CircuitProbeRoute{}, false
	}
	if m := strings.TrimSpace(channel.ProbeModel); m != "" {
		probeModel = m
	}
	if !ServesModel(*channel, probeModel) {
		return balancer.CircuitProbeRoute{}, false
	}
	endpoint, capability, ok := op.CircuitProbeEndpointForScope(target.Endpoint, target.Capability)
	if !ok {
		return balancer.CircuitProbeRoute{}, false
	}
	return balancer.CircuitProbeRoute{Endpoint: endpoint, Capability: capability}, true
}

// ServesModel accepts selected, unmapped upstream names and mapping targets,
// never a mapped request alias or an invented model.
func ServesModel(ch model.Channel, upstreamModel string) bool {
	upstreamModel = strings.TrimSpace(upstreamModel)
	if upstreamModel == "" {
		return false
	}
	for _, name := range model.ChannelSelectedModelNames(ch) {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if mapped, ok := model.ModelMappingLookup(ch.ModelMapping, name); ok && !strings.EqualFold(mapped, name) {
			continue
		}
		if strings.EqualFold(name, upstreamModel) {
			return true
		}
	}
	for _, mapped := range ch.ModelMapping {
		if strings.TrimSpace(mapped) != "" && strings.EqualFold(strings.TrimSpace(mapped), upstreamModel) {
			return true
		}
	}
	return false
}

// Key cooldown/hold is deliberately ignored: probing is testing a blocked key.
func probeKey(ch model.Channel, keyID int) (model.ChannelKey, bool) {
	if keyID <= 0 {
		return model.ChannelKey{}, false
	}
	for _, key := range ch.Keys {
		if key.ID != keyID {
			continue
		}
		if !key.Enabled || strings.TrimSpace(key.ChannelKey) == "" {
			return model.ChannelKey{}, false
		}
		return key, true
	}
	return model.ChannelKey{}, false
}

// Prefer a concrete scope. A manual check after reset has no breaker to clear.
func targets(ch model.Channel, keyID int, probeModel string) []balancer.CircuitProbeTarget {
	probeModel = strings.TrimSpace(probeModel)
	targets := make([]balancer.CircuitProbeTarget, 0, 2)
	seen := make(map[string]struct{}, 2)
	for _, entry := range balancer.ListChannelCircuits(ch.ID) {
		if entry.KeyID != keyID || entry.Model != probeModel {
			continue
		}
		switch entry.State {
		case "open", "held":
		default:
			continue
		}
		scopeKey := entry.Endpoint + "\x00" + entry.Capability
		if _, ok := seen[scopeKey]; ok {
			continue
		}
		seen[scopeKey] = struct{}{}
		targets = append(targets, balancer.CircuitProbeTarget{
			ChannelID: ch.ID, KeyID: keyID, Model: probeModel,
			Endpoint: entry.Endpoint, Capability: entry.Capability,
		})
	}
	if len(targets) == 0 && ch.Enabled && ServesModel(ch, probeModel) {
		if _, ok := probeKey(ch, keyID); ok {
			if pt, ok := balancer.ProtectionProbeTarget(ch.ID); ok && pt.KeyID == keyID && pt.Model == probeModel {
				targets = append(targets, pt)
			} else if balancer.HasRecentFaultReset(ch.ID) {
				targets = append(targets, balancer.CircuitProbeTarget{
					ChannelID: ch.ID, KeyID: keyID, Model: probeModel,
					Endpoint: op.AuditEndpointForChannel(ch), Diagnostic: true,
				})
			}
		}
	}
	return targets
}

func runProbe(ctx context.Context, claim balancer.CircuitProbeClaim) balancer.CircuitProbeReport {
	lookupCtx, cancel := context.WithTimeout(ctx, lookupBudget)
	channel, err := op.ChannelGet(claim.Target.ChannelID, lookupCtx)
	cancel()
	confirmed := balancer.ConfirmedProbeOutage(claim.Target)
	if err != nil || channel == nil || !channel.Enabled ||
		(!claim.Manual && (!confirmed || channel.ResolveCircuitMode() == model.CircuitModeDirect)) {
		return balancer.CircuitProbeReport{Outcome: modeltest.CircuitProbeOutcomeSkipped}
	}
	probeModel := strings.TrimSpace(claim.Target.Model)
	if m := strings.TrimSpace(channel.ProbeModel); m != "" {
		probeModel = m
	}
	// No extra deadline: caller cancellation must not become a channel fault.
	result := modeltest.RunRecoveryProbe(ctx, *channel, claim.Target.KeyID, probeModel, claim.Route.Endpoint, claim.Route.Capability, !confirmed || balancer.ProbeArithmeticOnly(channel.ID))
	return balancer.CircuitProbeReport{
		Recovered: result.Recovered, Attributable: result.Attributable,
		StatusCode: result.StatusCode, RetryAfter: result.RetryAfter,
		Prompt: result.Prompt, Answer: result.Answer,
		Duration: result.Duration, Outcome: result.Outcome,
	}
}
