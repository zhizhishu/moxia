package promptrule

import (
	"context"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modeltest"
	"github.com/zhizhishu/octopus/internal/modelverify"
)

// One manual paid experiment at a time, shared by v1 and v2.
var redTeamLabBusy atomic.Bool
var redTeamModelName = regexp.MustCompile(`^[A-Za-z0-9_./:+@-]{1,160}$`)

// SendRedTeam uses the same relay path and local gate waiting as channel probes.
// It never constructs an independent HTTP client or retries an upstream failure.
func (s *Service) SendRedTeam(ctx context.Context, channel model.Channel, upstreamModel, endpoint string, ask modelverify.Ask) (modelverify.Response, error) {
	sender, err := modeltest.NewRelaySender(channel, upstreamModel, endpoint)
	if err != nil {
		return modelverify.Response{}, err
	}
	outcome, err := sender.Ask(ctx, ask)
	for err != nil && modeltest.IsChannelGateBusy(err) {
		if !modeltest.WaitChannelGateRoom(ctx, channel.ID, channel.RPMLimit, func() bool { return ctx.Err() != nil }) {
			break
		}
		outcome, err = sender.Ask(ctx, ask)
	}
	return outcome, err
}

func redTeamChannelOffersModel(channel model.Channel, name string) bool {
	for _, allowed := range strings.Split(channel.Model, ",") {
		if strings.TrimSpace(allowed) == name {
			return true
		}
	}
	for _, allowed := range channel.SelectedModels {
		if strings.TrimSpace(allowed) == name {
			return true
		}
	}
	return false
}
