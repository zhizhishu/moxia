// Package audit provides administrator audit use-cases without owning workers.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modeltest"
	"github.com/zhizhishu/octopus/internal/modelverify/behavior"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

const (
	DefaultTimeoutSeconds = 180
	MaxTimeoutSeconds     = 300
)

type RunResponse struct {
	ChannelID     int                 `json:"channel_id"`
	ChannelName   string              `json:"channel_name"`
	UpstreamModel string              `json:"upstream_model"`
	Endpoint      string              `json:"endpoint"`
	DurationMs    int                 `json:"duration_ms"`
	Report        behavior.ViewReport `json:"report"`
}

// TimeoutFor preserves the manual run's base timeout and shared probe scaling.
func TimeoutFor(ids []behavior.ProbeID, timeoutSeconds int) int {
	timeout := timeoutSeconds
	if timeout <= 0 {
		timeout = DefaultTimeoutSeconds
	}
	if timeout > MaxTimeoutSeconds {
		timeout = MaxTimeoutSeconds
	}
	// 与队列同口径：现役探针无按请求量加成，超时保持原 base/上限口径
	// （AuditTimeoutFor 现在直接透传 base）。
	probeNames := make([]string, len(ids))
	for i, id := range ids {
		probeNames[i] = string(id)
	}
	return op.AuditTimeoutFor(probeNames, timeout)
}

// RunPrepared executes an already admitted manual run. The handler retains sender
// creation, context lifetime and the shared single-flight gate; workers are unchanged.
func RunPrepared(ctx, requestCtx context.Context, channel *model.Channel, modelName, upstreamModel, endpoint string, ids []behavior.ProbeID, sender *modeltest.RelaySender, logID int64) RunResponse {
	started := time.Now()
	ctx = WithFingerprintPromptMode(ctx)
	// 家族判定统一用宣称型号（映射前），与下面 BuildReport 的 modelName 同源。
	ctx = behavior.WithClaimedModel(ctx, modelName)
	results := behavior.Run(ctx, ids, sender, upstreamModel)
	report := behavior.ToView(behavior.BuildReport(results, modelName))

	// 结论落库: 仅当请求显式带 log_id 时才写回那行(trigger=manual, 先到先得)。
	if logID > 0 {
		if reportJSON, err := json.Marshal(report); err == nil {
			if err := op.RelayLogMarkAudited(requestCtx, logID, string(report.Verdict), report.Score, behavior.CountScoredViewFindings(report.Findings), "manual", string(reportJSON)); err != nil {
				log.Warnf("manual model audit persist for log %d failed: %v", logID, err)
			}
		}
	}

	return RunResponse{
		ChannelID:     channel.ID,
		ChannelName:   channel.Name,
		UpstreamModel: upstreamModel,
		Endpoint:      endpoint,
		DurationMs:    int(time.Since(started).Milliseconds()),
		Report:        report,
	}
}

func ParseProbes(raw []string) ([]behavior.ProbeID, error) {
	if len(raw) == 0 {
		return behavior.DefaultProbes(), nil
	}
	out := make([]behavior.ProbeID, 0, len(raw))
	seen := map[behavior.ProbeID]struct{}{}
	for _, item := range raw {
		id := behavior.ProbeID(strings.TrimSpace(item))
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		if !KnownProbe(id) {
			return nil, fmt.Errorf("unknown probe %q", id)
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("probes is empty")
	}
	return out, nil
}

func KnownProbe(id behavior.ProbeID) bool {
	// 用“注册表里有没有”判存在，而不是拿 DefaultProbes 当白名单：
	// 指纹探针刻意默认关闭（开销高），但手动勾选时必须能跑。
	return behavior.IsKnownProbe(id)
}

func WithFingerprintPromptMode(ctx context.Context) context.Context {
	mode := behavior.FingerprintPromptRandom
	if random, err := op.SettingGetBool(model.SettingKeyModelAuditFingerprintRandomPrompts); err == nil && !random {
		mode = behavior.FingerprintPromptFixed
	}
	return behavior.WithFingerprintPromptMode(ctx, mode)
}
