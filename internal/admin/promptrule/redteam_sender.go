package promptrule

import (
	"context"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modeltest"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// One manual paid experiment at a time, shared by v1 and v2.
var redTeamLabBusy atomic.Bool
var redTeamModelName = regexp.MustCompile(`^[A-Za-z0-9_./:+@-]{1,160}$`)

// SendRedTeam uses the same relay path and local gate waiting as channel probes.
// It never constructs an independent HTTP client or retries an upstream failure.
//
// planID > 0 是这次实验模拟的方案（见 modeltest.RelaySender.SetSimulatedPlanID）：relay
// 内测入口据此读提示词规则并按 (方案, 渠道) 判脱敏。planID = 0 = 不模拟，行为与改造前
// 逐字一致（渠道自测的题目原样到达上游）。
func (s *Service) SendRedTeam(ctx context.Context, channel model.Channel, upstreamModel, endpoint string, planID int, ask modelverify.Ask) (modelverify.Response, error) {
	sender, err := modeltest.NewRelaySender(channel, upstreamModel, endpoint)
	if err != nil {
		return modelverify.Response{}, err
	}
	// 标记必须在第一次 Ask（以及闸门忙后的重试）之前打上：只有它让内测入口按模拟方案
	// 读规则；没标记时 relay 侧的判定一个字都不变。
	sender.SetSimulatedPlanID(planID)
	outcome, err := sender.Ask(ctx, ask)
	for err != nil && modeltest.IsChannelGateBusy(err) {
		if !waitForRedTeamGateRoom(ctx, channel) {
			break
		}
		outcome, err = sender.Ask(ctx, ask)
	}
	return outcome, err
}

// A backoff tick is not an admission. While the same gate is still full, keep
// the observed local 429 instead of starting another relay request that could
// expire before reaching admission. Ask still acquires the real ticket.
func waitForRedTeamGateRoom(ctx context.Context, channel model.Channel) bool {
	for modeltest.WaitChannelGateRoom(ctx, channel.ID, channel.RPMLimit, nil) {
		if balancer.ChannelGateHasRoom(channel.ID, channel.MaxConcurrent, channel.RPMLimit, channel.TPMLimit) {
			return ctx.Err() == nil
		}
	}
	return false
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
