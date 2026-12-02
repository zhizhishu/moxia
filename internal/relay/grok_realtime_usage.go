package relay

import (
	"math"
	"strings"

	"github.com/zhizhishu/octopus/internal/price"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

// grokRealtimeUsage 是 OpenAI Realtime response.done 的 usage 形态（xAI 兼容）。
type grokRealtimeUsage struct {
	TotalTokens       int `json:"total_tokens"`
	InputTokens       int `json:"input_tokens"`
	OutputTokens      int `json:"output_tokens"`
	InputTokenDetails struct {
		CachedTokens int `json:"cached_tokens"`
		TextTokens   int `json:"text_tokens"`
		AudioTokens  int `json:"audio_tokens"`
	} `json:"input_token_details"`
}

// grokRealtimeEventHasAudio 同 sub2api grokRealtimeEventHasAudio：type 含 audio、不是转写、
// 且 audio/delta 非空。二进制帧（audio transport=binary）在调用处直接算音频。
func grokRealtimeEventHasAudio(ev *grokRealtimeEvent) bool {
	t := strings.ToLower(ev.Type)
	if !strings.Contains(t, "audio") || strings.Contains(t, "transcript") {
		return false
	}
	return strings.TrimSpace(ev.Delta) != "" || strings.TrimSpace(ev.Audio) != ""
}

// applyGrokRealtimeCost 见文件头"计费"一节。
func applyGrokRealtimeCost(metrics *rawProtocolRelayMetrics, actualModel string, s *grokRealtimeSession) {
	if metrics == nil || s == nil {
		return
	}
	if s.UsageSeen {
		// 先把 token 落账（日志里能看到用量），按分钟计费时再覆盖金额。
		metrics.SetUsage(actualModel, s.Usage)
	}
	snapshot := metrics.currentBillingSnapshot(actualModel)
	modelPrice := price.GetLLMPrice(snapshot.BillingModelName)
	if modelPrice == nil || modelPrice.PerCall <= 0 {
		if !s.UsageSeen {
			log.Warnf("realtime cost: model %q has no per_call (per-minute) price and upstream reported no usage, billing 0 for this session", snapshot.BillingModelName)
		}
		return
	}
	minutes := grokRealtimeBillableMinutes(s)
	multiplier := snapshot.FinalMultiplier
	if multiplier <= 0 {
		multiplier = 1
	}
	snapshot.FinalInputCost, snapshot.FinalCacheReadCost, snapshot.FinalCacheWriteCost = 0, 0, 0
	snapshot.FinalOutputCost = modelPrice.PerCall * minutes * multiplier
	metrics.BillingSnapshot = snapshot
	metrics.Stats.InputCost = 0
	metrics.Stats.OutputCost = snapshot.FinalOutputCost
}

// grokRealtimeBillableMinutes：会话里没出现过音频（例如只握手就断、或纯文本会话）→ 0 分钟，
// 与 sub2api grokRealtimeBillingResult 的 audioObserved 闸门一致；否则按实际时长（分钟，小数）。
func grokRealtimeBillableMinutes(s *grokRealtimeSession) float64 {
	if s == nil || !s.AudioObserved || s.Duration <= 0 {
		return 0
	}
	return math.Round(s.Duration.Minutes()*1e6) / 1e6
}
