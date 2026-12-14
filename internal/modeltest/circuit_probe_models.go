package modeltest

import (
	"context"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/helper"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Discovery is an early rejection, never proof of recovery. Use the exact
// enabled key and the existing transport; never fall through to another key.
func RunRecoveryProbe(ctx context.Context, ch dbmodel.Channel, keyID int, name, ep, capability string, arithmeticOnly bool) CircuitProbeResult {
	key, ok := circuitProbeKey(ch, keyID)
	if !ok || !ch.Enabled || ch.ID <= 0 || strings.TrimSpace(name) == "" ||
		ch.Type == outbound.OutboundTypeSystemOne || ch.Type == outbound.OutboundTypeOpenAIDecisions ||
		ch.Type == outbound.OutboundTypeOpenAIModeration {
		return CircuitProbeResult{Outcome: CircuitProbeOutcomeSkipped}
	}
	if !arithmeticOnly && !skipDiscovery(ch, ep) {
		started := time.Now()
		discovery := ch
		discovery.Keys = []dbmodel.ChannelKey{key}
		discovery.MatchRegex = nil
		lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
		models, err := helper.FetchModels(lookup, discovery)
		cancel()
		if ctx.Err() != nil {
			return CircuitProbeResult{Outcome: CircuitProbeOutcomeCanceled}
		}
		if err != nil || !nonEmptyModelList(models) {
			// FetchModels does not expose response headers. Never assume an
			// opaque HTTP failure was a temporary outage.
			result := CircuitProbeResult{ChannelID: ch.ID, ChannelKeyID: keyID, UpstreamModel: name,
				Endpoint: ep, Capability: capability, Duration: time.Since(started), Outcome: "discovery_failed"}
			if relay.ClassifyCircuitProbeTransportFailure(err) {
				result.Attributable, result.Outcome = true, CircuitProbeOutcomeTransport
			}
			return result
		}
	}
	// RunCircuitProbe historically suppresses attribution for any disabled
	// breaker. Keep the outage verdict on this local copy for gentle rest,
	// without enabling a real breaker on the channel.
	if ch.ResolveCircuitMode() == dbmodel.CircuitModeGentle {
		ch.DisableCircuitBreaker = false
	}
	return RunCircuitProbe(ctx, ch, keyID, name, ep, capability)
}

func skipDiscovery(ch dbmodel.Channel, endpoint string) bool {
	return modelTestUsesCodexFingerprint(&ch, endpoint) ||
		(shouldApplyChannelCloak(ch.Cloak) && (ch.Type == outbound.OutboundTypeAnthropic ||
			ch.Cloak.Shape == "claude" || ch.Cloak.Shape == "codex"))
}

func nonEmptyModelList(models []string) bool {
	for _, m := range models {
		if strings.TrimSpace(m) != "" {
			return true
		}
	}
	return false
}
