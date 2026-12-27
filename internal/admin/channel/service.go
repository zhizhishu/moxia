// Package channel provides channel administration use-cases without HTTP binding.
package channel

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/helper"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modeltest"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"gorm.io/gorm"
)

func List(ctx context.Context) ([]model.Channel, error) {
	channels, err := op.ChannelList(ctx)
	if err != nil {
		return nil, err
	}
	for i, channel := range channels {
		stats := op.StatsChannelGet(channel.ID)
		channels[i].Stats = &stats
		circuitStatus := balancer.SnapshotChannel(channel.ID)
		channels[i].CircuitTripped = circuitStatus.Tripped
		channels[i].CircuitRemainingSecs = circuitStatus.RemainingSeconds
		channels[i].CircuitOpenKeys = circuitStatus.OpenKeys
	}
	return channels, nil
}

func IsUniqueConstraintViolation(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "duplicate entry") ||
		strings.Contains(msg, "duplicate key")
}

func Test(ctx context.Context, request model.ChannelTestRequest) (model.ModelTestResponse, error) {
	return modeltest.RunChannel(ctx, request.Channel, model.ModelTestRequest{
		Model:                request.Model,
		Endpoint:             request.Endpoint,
		TestUpstreamEndpoint: request.TestUpstreamEndpoint,
		ChannelKeyID:         request.ChannelKeyID,
		Prompt:               request.Prompt,
		Size:                 request.Size,
		Quality:              request.Quality,
		Stream:               request.Stream,
		TimeoutSeconds:       request.TimeoutSeconds,
		Concurrency:          request.Concurrency,
	})
}

type ProxyTestResult struct {
	OK      bool   `json:"ok"`
	DelayMs int64  `json:"delay_ms"`
	Message string `json:"message"`
}

func TestProxy(ctx context.Context, ch *model.Channel) ProxyTestResult {
	start := time.Now()
	_, _, err := helper.CheckChannelProxyConnectivity(ctx, ch)
	delayMs := time.Since(start).Milliseconds()
	if err != nil {
		return ProxyTestResult{OK: false, DelayMs: delayMs, Message: err.Error()}
	}
	return ProxyTestResult{OK: true, DelayMs: delayMs, Message: ""}
}

func Create(ctx context.Context, channel *model.Channel) error {
	if err := op.ChannelCreate(channel, ctx); err != nil {
		return err
	}
	stats := op.StatsChannelGet(channel.ID)
	channel.Stats = &stats
	return nil
}

func Update(ctx context.Context, req *model.ChannelUpdateRequest) (*model.Channel, error) {
	channel, err := op.ChannelUpdate(req, ctx)
	if err != nil {
		return nil, err
	}
	stats := op.StatsChannelGet(channel.ID)
	channel.Stats = &stats
	return channel, nil
}
