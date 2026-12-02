package audit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify/numberdist"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

const HlwyPlanConditionsNote = "请求体与采样条件在开跑前不伪造预览：跑完按实际观测记录，条件变了会当场停止采样。"

func HlwyEnabled(ctx context.Context) bool {
	enabled, err := op.SettingGetBool(model.SettingKeyModelAuditHlwyEnabled)
	if err != nil {
		// 读不到就当关着：这是一个“要不要花钱”的开关，默认必须是不花。
		return false
	}
	return enabled
}

func HlwyPlan(ctx context.Context, channelID int, baselineID string, samples int) (map[string]any, int, error) {
	channel, err := op.ChannelGet(channelID, ctx)
	if err != nil {
		return nil, http.StatusNotFound, errors.New("渠道不存在")
	}
	if !outbound.IsChatChannelType(channel.Type) {
		return nil, http.StatusBadRequest,
			fmt.Errorf("渠道类型 %d 不支持 hlwy 数字采样（需要 chat 家族）", int(channel.Type))
	}
	resolved, err := op.HlwyBaselineResolve(ctx, baselineID)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, op.ErrHlwyBaselineNotFound) {
			status = http.StatusNotFound
		}
		return nil, status, err
	}
	// 开关关着不是错误：计划照实给出，只是 enabled=false，页面据此置灰提交键。
	return map[string]any{
		"kind":                   model.AuditKindHlwy,
		"enabled":                HlwyEnabled(ctx),
		"samples":                samples,
		"max_calls":              samples,
		"timeout_seconds":        op.HlwyRunTimeout(samples),
		"sample_timeout_seconds": int(op.HlwySampleTimeout / time.Second),
		"protocol_id":            numberdist.ProtocolID,
		"baseline":               resolved.Entry(),
		"conditions_note":        HlwyPlanConditionsNote,
	}, 0, nil
}
