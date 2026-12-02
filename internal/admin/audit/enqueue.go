package audit

import (
	"context"

	"github.com/zhizhishu/octopus/internal/op"
)

func Enqueue(ctx context.Context, in op.ModelAuditEnqueueInput) (int64, error) {
	// 探针 ID 与 /run 同一套校验（parseAuditProbes：退役/未知一律报错、去重、规范化）。
	// 入队是花钱动作：显式退役/未知必须 400，混入现役也不能默默发付费请求；
	// 空 probes 保持原语义（不写 CSV，worker 侧按默认集合跑、预设显示标准）。
	probes := in.Probes
	if len(probes) > 0 {
		parsed, parseErr := ParseProbes(in.Probes)
		if parseErr != nil {
			return 0, parseErr
		}
		probes = make([]string, 0, len(parsed))
		for _, id := range parsed {
			probes = append(probes, string(id))
		}
	}
	return op.ModelAuditEnqueue(ctx, op.ModelAuditEnqueueInput{
		ChannelID:      in.ChannelID,
		Models:         in.Models,
		Probes:         probes,
		TimeoutSeconds: in.TimeoutSeconds,
		LogID:          in.LogID,
		Trigger:        "manual",
	})
}
