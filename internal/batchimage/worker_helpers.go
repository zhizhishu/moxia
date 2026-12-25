package batchimage

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
)

// channelContextOf 把渠道 + 密钥变成 provider 要的形状。
//
// 【密钥只在这里出现一次】它是唯一把 ChannelKey 原文交给 provider 的地方。
// 除了这里和 Resolver，别处都不该碰密钥原文。
func channelContextOf(channel *model.Channel, channelKey *model.ChannelKey) ChannelContext {
	out := ChannelContext{ChannelID: channel.ID}
	if channelKey != nil {
		out.ChannelKeyID = channelKey.ID
		out.CredentialGeneration = channelKey.CredentialGeneration
		if out.CredentialGeneration == 0 && channel != nil {
			out.CredentialGeneration = channel.CredentialGeneration
		}
		// ChannelKey 在本仓里就是一个字符串密钥。对 gemini_api 它是 API key，
		// 对 Vertex 它是服务账号 JSON 原文——这个差别由渠道配置的 provider 决定，
		// 不由密钥栏的形状决定（密钥栏只有一列）。
		out.APIKey = channelKey.ChannelKey
	}
	out.BaseURL = channel.GetBaseUrl()
	// 运行期限额随绑定一起快照进上下文：额度紧张时只能等下一轮，不许换 Key
	// 换渠道（理由见 ChannelContext.MaxConcurrent 的注释）。渠道没配限额时是 0，
	// 闸门按「不限」处理——旧任务行因此不受影响。
	out.MaxConcurrent = channel.MaxConcurrent
	out.RPMLimit = channel.RPMLimit
	out.TPMLimit = channel.TPMLimit
	if channel.BatchImage != nil {
		out.ProjectID = strings.TrimSpace(channel.BatchImage.ProjectID)
		out.Location = strings.TrimSpace(channel.BatchImage.Location)
		out.GCSBucket = strings.TrimSpace(channel.BatchImage.GCSBucket)
		out.GCSPrefix = strings.TrimSpace(channel.BatchImage.GCSPrefix)
	}
	// 自定义头照抄渠道配置（有些部署要靠它过网关）。
	if len(channel.CustomHeader) > 0 {
		out.Headers = make(map[string]string, len(channel.CustomHeader))
		for _, header := range channel.CustomHeader {
			if strings.TrimSpace(header.HeaderKey) == "" {
				continue
			}
			out.Headers[header.HeaderKey] = header.HeaderValue
		}
	}
	return out
}
