package circuit_probe

import (
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

const (
	DefaultDailyCap        = 200
	DefaultChannelDailyCap = 20
	DefaultMaxStreak       = 3
)

// Config fails closed for switches and retains shipped budgets on bad reads.
// Zero is an intentional unlimited budget, never a lookup-error fallback.
func Config() balancer.CircuitProbeConfig {
	cfg := balancer.CircuitProbeConfig{
		GlobalDailyCap:  DefaultDailyCap,
		ChannelDailyCap: DefaultChannelDailyCap,
		MaxStreak:       DefaultMaxStreak,
	}
	if value, err := op.SettingGetBool(model.SettingKeyCircuitProbeEnabled); err == nil {
		cfg.Enabled = value
	}
	if value, err := op.SettingGetBool(model.SettingKeyCircuitProbeEmbeddingsEnabled); err == nil {
		cfg.EmbeddingsEnabled = value
	}
	if value, err := op.SettingGetInt(model.SettingKeyCircuitProbeDailyCap); err == nil && value >= 0 {
		cfg.GlobalDailyCap = value
	}
	if value, err := op.SettingGetInt(model.SettingKeyCircuitProbeChannelDailyCap); err == nil && value >= 0 {
		cfg.ChannelDailyCap = value
	}
	if value, err := op.SettingGetInt(model.SettingKeyCircuitProbeMaxConsecutiveFailures); err == nil && value > 0 {
		cfg.MaxStreak = value
	}
	return cfg
}

func ChannelEnabled(ctx context.Context, channelID int) bool {
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	channel, err := op.ChannelGet(channelID, ctx)
	return err == nil && channel != nil && channel.ProbeEnabled
}

func ChannelProbeOverrides(ctx context.Context, channelID int) balancer.CircuitProbeChannelOverrides {
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	channel, err := op.ChannelGet(channelID, ctx)
	if err != nil || channel == nil {
		return balancer.CircuitProbeChannelOverrides{}
	}
	return balancer.CircuitProbeChannelOverrides{
		DailyCap:  channel.ProbeDailyCap,
		MaxStreak: channel.ProbeMaxFailures,
	}
}

func ChannelDailyCap(ctx context.Context, channelID, globalCap int) int {
	if channelID <= 0 {
		return globalCap
	}
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	channel, err := op.ChannelGet(channelID, ctx)
	if err != nil || channel == nil || channel.ProbeDailyCap <= 0 {
		return globalCap
	}
	return channel.ProbeDailyCap
}

func channelDailyCaps(ctx context.Context) map[int]int {
	caps := map[int]int{}
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	channels, err := op.ChannelList(ctx)
	if err != nil {
		log.Warnf("circuit probe: read channel probe caps: %v", err)
		return caps
	}
	for _, channel := range channels {
		if channel.ProbeDailyCap > 0 {
			caps[channel.ID] = channel.ProbeDailyCap
		}
	}
	return caps
}
