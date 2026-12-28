package assistant

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Target is one selectable chat model on an existing enabled channel.
type Target struct {
	ChannelID   int    `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	Model       string `json:"model"`
	Protocol    string `json:"protocol"`
}

// ErrTargetUnavailable reports that the requested channel/model pair is not an
// enabled, chat-capable assistant target. It deliberately carries no channel
// details such as URLs or credentials.
var ErrTargetUnavailable = errors.New("assistant target unavailable")

// ListTargets returns enabled chat channels and the request model names they
// actually serve: selected models plus mapping aliases whose mapped upstream is
// selected. Non-chat channels (embeddings, SystemOne, Decisions, Moderation and
// the retired type) are never listed.
func ListTargets(ctx context.Context) ([]Target, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	channels, err := op.ChannelList(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, errors.New("assistant targets unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Slice(channels, func(i, j int) bool {
		return channels[i].ID < channels[j].ID
	})
	targets := make([]Target, 0)
	for _, channel := range channels {
		if !assistantChannelUsable(channel) {
			continue
		}
		for _, modelName := range assistantChannelRequestModels(channel) {
			targets = append(targets, Target{
				ChannelID:   channel.ID,
				ChannelName: channel.Name,
				Model:       modelName,
				Protocol:    op.AuditProbeProtocol(channel.Type),
			})
		}
	}
	return targets, nil
}

func assistantChannelUsable(channel model.Channel) bool {
	return channel.ID > 0 && channel.Enabled && outbound.IsChatChannelType(channel.Type)
}

// Use the same selected models and alias visibility as the routing layer.
func assistantChannelRequestModels(channel model.Channel) []string {
	served := op.ChannelRequestNames(channel)
	names := make([]string, 0, len(served))
	for _, request := range served {
		names = append(names, request)
	}
	sort.Slice(names, func(i, j int) bool {
		left, right := strings.ToLower(names[i]), strings.ToLower(names[j])
		if left != right {
			return left < right
		}
		return names[i] < names[j]
	})
	return names
}

func assistantResolveRequestModel(channel model.Channel, modelName string) (string, bool) {
	name := model.CleanOneMillionCapabilityModelName(strings.TrimSpace(modelName))
	if name == "" {
		return "", false
	}
	request, ok := op.ChannelRequestNames(channel)[strings.ToLower(name)]
	if !ok {
		return "", false
	}
	return request, true
}
