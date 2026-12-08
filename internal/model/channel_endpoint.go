package model

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

func (c *Channel) GetBaseUrl() string {
	if c == nil || len(c.BaseUrls) == 0 {
		return ""
	}

	bestURL := ""
	bestDelay := 0
	bestSet := false

	for _, bu := range c.BaseUrls {
		if bu.URL == "" {
			continue
		}
		if !bestSet || bu.Delay < bestDelay {
			bestURL = bu.URL
			bestDelay = bu.Delay
			bestSet = true
		}
	}

	return bestURL
}

// VerbatimRequestBaseURL is the chat URL for a type-6 channel.
// The stored base URL is the chat request. An absolute chat-path override
// replaces it. Embedding requests use an absolute embeddings path only;
// a missing or relative embeddings path returns empty so the caller can skip
// the channel instead of posting to the chat URL.
func (c *Channel) VerbatimRequestBaseURL(embedding bool) string {
	if c == nil {
		return ""
	}
	if embedding {
		if abs, ok, err := xurl.ParseEndpointOverride(c.OpenAIEmbeddingsPath); err == nil && ok {
			return abs
		}
		return ""
	}
	if abs, ok, err := xurl.ParseEndpointOverride(c.OpenAIChatPath); err == nil && ok {
		return abs
	}
	return c.GetBaseUrl()
}

func (c *Channel) GetOpenAIChatBaseUrl() string {
	if c == nil {
		return ""
	}
	baseURL := c.GetBaseUrl()
	chatPath := strings.TrimSpace(c.OpenAIChatPath)
	if chatPath == "" {
		return baseURL
	}
	joined, err := xurl.JoinCustomOpenAIChatPath(baseURL, chatPath)
	if err != nil {
		return baseURL
	}
	return joined
}

// GetOpenAIEmbeddingsBaseUrl 把渠道的嵌入自定义路径拼进 base url（与
// GetOpenAIChatBaseUrl 同款拼法）。空路径 = 原样返回 base url，存量渠道行为不变。
func (c *Channel) GetOpenAIEmbeddingsBaseUrl() string {
	if c == nil {
		return ""
	}
	baseURL := c.GetBaseUrl()
	embeddingsPath := strings.TrimSpace(c.OpenAIEmbeddingsPath)
	if embeddingsPath == "" {
		return baseURL
	}
	joined, err := xurl.JoinCustomOpenAIEmbeddingsPath(baseURL, embeddingsPath)
	if err != nil {
		return baseURL
	}
	return joined
}

// 渠道级路径逃生口（图片/视频/任务查询）。
//
// 这三个方法的共同约定：返回的是**要直接传给 xurl.JoinOpenAIPath 的路径串**，
// 字段为空时返回默认值（= 改动前的标准路径，一字节不变）。判据单一来源，
// 调用点不用各写一遍判空。
const (
	openAIImagesDefaultPrefix = "/v1"
	openAIImagesSegment       = "/images"
	openAIVideosDefaultPrefix = "/v1/videos" // 必须与 relay.videoUpstreamPath 的前缀一致
)

// GetOpenAIImagesPath 返回图片端点的上游路径（要传给 JoinOpenAIPath 的串）。
//
// endpoint 是 canonical 的 /images/generations | /images/edits | /images/variations。
//   - 字段为空："/v1" + endpoint（存量行为，一字节不变）；
//   - 字段非空：用字段值替换 "/v1/images" 这段前缀，**操作段必须留着**
//     （填 /openai/images 后 generations 打到 /openai/images/generations）。
func (c *Channel) GetOpenAIImagesPath(endpoint string) string {
	defaultPath := openAIImagesDefaultPrefix + endpoint
	if c == nil {
		return defaultPath
	}
	override := strings.TrimSpace(c.OpenAIImagesPath)
	if override == "" {
		return defaultPath
	}
	operation := strings.TrimPrefix("/"+strings.Trim(strings.TrimSpace(endpoint), "/"), openAIImagesSegment)
	return strings.TrimRight(override, "/") + operation
}

// GetOpenAIVideosPath 返回视频创建/查询的**前缀**路径（要传给 JoinOpenAIPath 的串）。
//
// 空 = /v1/videos（存量行为）。非空只替换 /v1/videos 这一段前缀，
// /generations | /edits | /extensions 子路径与 /{id}[/content] 由调用方拼在后面——
// 丢掉 kind 子路径会让 edits 任务打到 generations 上去。
func (c *Channel) GetOpenAIVideosPath() string {
	if c == nil {
		return openAIVideosDefaultPrefix
	}
	if override := strings.TrimSpace(c.OpenAIVideosPath); override != "" {
		return strings.TrimRight(override, "/")
	}
	return openAIVideosDefaultPrefix
}

// GetOpenAITasksPath 返回任务查询/取成品的路径覆盖（要传给 JoinOpenAIPath 的串）。
//
// 空串 = 不覆盖：查询与创建同前缀（存量行为）。非空时查询/取成品用这个前缀 +
// /{id}[/content]，创建仍然走 GetOpenAIVideosPath()。
func (c *Channel) GetOpenAITasksPath() string {
	if c == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(c.OpenAITasksPath), "/")
}
