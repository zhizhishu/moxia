package op

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
)

// channelQueueSettingsAfterUpdate 返回「老行 + 本次 patch」合并后的
// （maxConcurrent, queueSize, queueTimeoutMs）。nil 字段沿用库里的值。
func channelQueueSettingsAfterUpdate(oldChannel model.Channel, req *model.ChannelUpdateRequest) (maxConcurrent, queueSize, queueTimeoutMs int) {
	maxConcurrent, queueSize, queueTimeoutMs = oldChannel.MaxConcurrent, oldChannel.QueueSize, oldChannel.QueueTimeoutMs
	if req == nil {
		return maxConcurrent, queueSize, queueTimeoutMs
	}
	if req.MaxConcurrent != nil {
		maxConcurrent = *req.MaxConcurrent
	}
	if req.QueueSize != nil {
		queueSize = *req.QueueSize
	}
	if req.QueueTimeoutMs != nil {
		queueTimeoutMs = *req.QueueTimeoutMs
	}
	return maxConcurrent, queueSize, queueTimeoutMs
}

// validateChannelQueueAfterUpdate 是部分更新后的整条渠道校验（只算排队这一组）：
// 合并结果不合法就包上 ErrChannelQueueSettings，handler 据此回 400。
func validateChannelQueueAfterUpdate(oldChannel model.Channel, req *model.ChannelUpdateRequest) error {
	maxConcurrent, queueSize, queueTimeoutMs := channelQueueSettingsAfterUpdate(oldChannel, req)
	if err := model.ValidateChannelQueueSettings(maxConcurrent, queueSize, queueTimeoutMs); err != nil {
		return fmt.Errorf("%w: %v", ErrChannelQueueSettings, err)
	}
	return nil
}

func channelRuntimeIdentityChanged(oldChannel model.Channel, req *model.ChannelUpdateRequest) bool {
	if req == nil {
		return false
	}
	if req.Type != nil && *req.Type != oldChannel.Type {
		return true
	}
	if req.BaseUrls != nil && !reflect.DeepEqual(normalizeBaseUrlsForCompare(*req.BaseUrls), normalizeBaseUrlsForCompare(oldChannel.BaseUrls)) {
		return true
	}
	if req.OpenAIChatPath != nil && strings.TrimSpace(*req.OpenAIChatPath) != strings.TrimSpace(oldChannel.OpenAIChatPath) {
		return true
	}
	if req.OpenAIModelsPath != nil && strings.TrimSpace(*req.OpenAIModelsPath) != strings.TrimSpace(oldChannel.OpenAIModelsPath) {
		return true
	}
	if req.CustomHeader != nil && !reflect.DeepEqual(normalizeHeadersForCompare(*req.CustomHeader), normalizeHeadersForCompare(oldChannel.CustomHeader)) {
		return true
	}
	if len(req.KeysToAdd) > 0 || len(req.KeysToDelete) > 0 {
		return true
	}
	if len(req.KeysToUpdate) > 0 {
		oldKeysByID := make(map[int]string, len(oldChannel.Keys))
		for _, key := range oldChannel.Keys {
			oldKeysByID[key.ID] = strings.TrimSpace(key.ChannelKey)
		}
		for _, keyUpdate := range req.KeysToUpdate {
			if keyUpdate.ChannelKey == nil {
				continue
			}
			if strings.TrimSpace(*keyUpdate.ChannelKey) != oldKeysByID[keyUpdate.ID] {
				return true
			}
		}
	}
	return false
}

func normalizeBaseUrlsForCompare(values []model.BaseUrl) []model.BaseUrl {
	if values == nil {
		return nil
	}
	normalized := make([]model.BaseUrl, 0, len(values))
	for _, value := range values {
		normalized = append(normalized, model.BaseUrl{
			URL:   strings.TrimRight(strings.TrimSpace(value.URL), "/"),
			Delay: value.Delay,
		})
	}
	return normalized
}

func normalizeHeadersForCompare(values []model.CustomHeader) []model.CustomHeader {
	if values == nil {
		return nil
	}
	normalized := make([]model.CustomHeader, 0, len(values))
	for _, value := range values {
		normalized = append(normalized, model.CustomHeader{
			HeaderKey:   strings.TrimSpace(value.HeaderKey),
			HeaderValue: strings.TrimSpace(value.HeaderValue),
		})
	}
	return normalized
}
