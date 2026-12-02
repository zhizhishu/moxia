package circuit_probe

import (
	"context"

	"github.com/zhizhishu/octopus/internal/relay/balancer"
)

// CircuitView embeds the unchanged legacy wire fields at the same JSON level.
type CircuitView struct {
	balancer.CircuitEntryView
	Probe *balancer.CircuitProbeProbeView `json:"probe,omitempty"`
}

type entryKey struct {
	keyID      int
	model      string
	endpoint   string
	capability string
}

func (s *Service) Circuits(channelID int) []CircuitView {
	entries := balancer.ListChannelCircuits(channelID)
	probes := make(map[entryKey]balancer.CircuitProbeProbeView)
	for _, entry := range balancer.SnapshotCircuitProbe(channelID).Entries {
		probes[entryKey{entry.KeyID, entry.Model, entry.Endpoint, entry.Capability}] = entry.Probe
	}
	views := make([]CircuitView, 0, len(entries))
	for _, entry := range entries {
		view := CircuitView{CircuitEntryView: entry}
		if probe, ok := probes[entryKey{entry.KeyID, entry.Model, entry.Endpoint, entry.Capability}]; ok {
			copied := probe
			view.Probe = &copied
		}
		views = append(views, view)
	}
	return views
}

type Totals struct {
	Used      int `json:"used"`
	Cap       int `json:"cap"`
	Recovered int `json:"recovered"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
}

func totalsWithCap(t balancer.CircuitProbeTotals, limit int) Totals {
	return Totals{Used: t.Used, Cap: limit, Recovered: t.Recovered, Failed: t.Failed, Skipped: t.Skipped}
}

type DetailResponse struct {
	ChannelID    int                               `json:"channel_id"`
	Day          string                            `json:"day"`
	Totals       Totals                            `json:"totals"`
	GlobalTotals Totals                            `json:"global_totals"`
	History      []balancer.CircuitProbeHistoryRow `json:"history"`
}

type StatsChannel struct {
	ChannelID int `json:"channel_id"`
	Used      int `json:"used"`
	Cap       int `json:"cap"`
	Recovered int `json:"recovered"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
}

type StatsResponse struct {
	Day      string         `json:"day"`
	Totals   Totals         `json:"totals"`
	Channels []StatsChannel `json:"channels"`
}

func (s *Service) Detail(ctx context.Context, id int) DetailResponse {
	cfg := Config()
	capEffective := ChannelDailyCap(ctx, id, cfg.ChannelDailyCap)
	view := balancer.SnapshotCircuitProbe(id)
	history := view.History
	if history == nil {
		history = []balancer.CircuitProbeHistoryRow{}
	}
	return DetailResponse{
		ChannelID: id, Day: view.Day,
		Totals:       totalsWithCap(view.Totals, capEffective),
		GlobalTotals: totalsWithCap(view.GlobalTotals, cfg.GlobalDailyCap), History: history,
	}
}

func (s *Service) Stats(ctx context.Context) StatsResponse {
	cfg := Config()
	view := balancer.SnapshotCircuitProbeGlobal()
	caps := channelDailyCaps(ctx)
	channels := make([]StatsChannel, 0, len(view.Channels))
	for _, channel := range view.Channels {
		limit, ok := caps[channel.ChannelID]
		if !ok {
			limit = cfg.ChannelDailyCap
		}
		t := totalsWithCap(channel.CircuitProbeTotals, limit)
		channels = append(channels, StatsChannel{
			ChannelID: channel.ChannelID, Used: t.Used, Cap: t.Cap,
			Recovered: t.Recovered, Failed: t.Failed, Skipped: t.Skipped,
		})
	}
	return StatsResponse{Day: view.Day, Totals: totalsWithCap(view.Totals, cfg.GlobalDailyCap), Channels: channels}
}
