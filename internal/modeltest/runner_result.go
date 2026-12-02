package modeltest

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/helper"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
)

func (r *modelRunner) succeed(channel *dbmodel.Channel, key dbmodel.ChannelKey, upstreamModel string, status int, duration int, response *transformermodel.InternalLLMResponse) {
	channelName := channelDisplayName(channel)
	r.recordAttempt(channel.ID, key.ID, channelName, upstreamModel, r.result.UpstreamPath, dbmodel.AttemptSuccess, status, duration, r.proxyAttemptMessage())
	r.result.Success = true
	r.result.Error = ""
	r.result.ErrorCode = ""
	r.result.StatusCode = status
	r.result.ChannelID = channel.ID
	r.result.ChannelName = channelName
	r.result.ChannelKeyID = key.ID
	r.result.UpstreamModel = upstreamModel
	r.result.ResponsePreview = responsePreview(response)
	if response != nil && response.IsEmbeddingResponse() && r.result.ResponsePreview == "" {
		// 嵌入响应里没有文字可预览（choices 为空）。用「N 条 × D 维」代替空预览，
		// 让渠道测试页一眼就能确认上游真的回了指定维度的向量，而不是靠"成功"两字猜。
		dim := 0
		if first := response.EmbeddingData[0]; first.Embedding.FloatArray != nil {
			dim = len(first.Embedding.FloatArray)
		}
		if dim > 0 {
			r.result.ResponsePreview = fmt.Sprintf("%d embedding(s) x %d dims", len(response.EmbeddingData), dim)
		} else {
			r.result.ResponsePreview = fmt.Sprintf("%d embedding(s)", len(response.EmbeddingData))
		}
	}
	if response != nil && response.Usage != nil {
		r.result.InputTokens = response.Usage.PromptTokens
		r.result.OutputTokens = response.Usage.CompletionTokens
	}
}

func channelDisplayName(channel *dbmodel.Channel) string {
	if channel == nil {
		return "channel"
	}
	if strings.TrimSpace(channel.Name) != "" {
		return channel.Name
	}
	if channel.ID > 0 {
		return fmt.Sprintf("channel_%d", channel.ID)
	}
	return "current channel"
}

func (r *modelRunner) fail(err error) {
	r.result.Success = false
	r.result.Error = err.Error()
}

func (r *modelRunner) ensureProxyConnectivity(ctx context.Context, channel *dbmodel.Channel, upstreamModel string) bool {
	if channel == nil || !channel.Proxy {
		return true
	}
	started := time.Now()
	info, status, err := helper.CheckChannelProxyConnectivity(ctx, channel)
	duration := int(time.Since(started).Milliseconds())
	r.applyProxyInfo(info, status)
	if err == nil {
		return true
	}
	msg := err.Error()
	if strings.TrimSpace(info.Description) != "" {
		msg = fmt.Sprintf("%s: %s", info.Description, msg)
	}
	r.recordAttempt(channel.ID, 0, channelDisplayName(channel), upstreamModel, "", dbmodel.AttemptFailed, status, duration, fmt.Sprintf("proxy connectivity failed: %s", msg))
	r.result.Error = fmt.Sprintf("proxy connectivity failed: %s", msg)
	r.result.ErrorCode = "proxy_connectivity_failed"
	r.result.StatusCode = status
	return false
}

func (r *modelRunner) applyProxyInfo(info helper.ChannelProxyInfo, status int) {
	if !info.Used {
		return
	}
	r.result.ProxyUsed = true
	r.result.ProxySource = info.Source
	r.result.ProxyScheme = info.Scheme
	r.result.ProxyTarget = info.Description
	r.result.ProxyStatus = status
}

func (r *modelRunner) proxyAttemptMessage() string {
	if !r.result.ProxyUsed {
		return ""
	}
	msg := "proxy connectivity ok"
	if strings.TrimSpace(r.result.ProxyTarget) != "" {
		msg += ": " + r.result.ProxyTarget
	}
	if r.result.ProxyStatus != 0 {
		msg += fmt.Sprintf(" (status %d)", r.result.ProxyStatus)
	}
	return msg
}

func (r *modelRunner) recordAttempt(channelID, keyID int, channelName, modelName, upstreamPath string, status dbmodel.AttemptStatus, statusCode int, duration int, msg string) {
	r.attempt++
	r.result.Attempts = append(r.result.Attempts, dbmodel.ChannelAttempt{
		ChannelID:    channelID,
		ChannelKeyID: keyID,
		ChannelName:  channelName,
		ModelName:    modelName,
		UpstreamPath: upstreamPath,
		AttemptNum:   r.attempt,
		Status:       status,
		Duration:     duration,
		Msg:          msg,
		ProxyUsed:    r.result.ProxyUsed,
		ProxySource:  r.result.ProxySource,
		ProxyScheme:  r.result.ProxyScheme,
		ProxyTarget:  r.result.ProxyTarget,
		ProxyStatus:  r.result.ProxyStatus,
	})
	if statusCode != 0 && r.result.StatusCode == 0 {
		r.result.StatusCode = statusCode
	}
}
