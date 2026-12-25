package relay

import "github.com/zhizhishu/moxia/internal/transformer/outbound"

// dedicatedEndpointSkipReason names the only endpoint a dedicated-protocol channel
// type serves. An empty result means the channel may take chat/embedding/responses
// traffic. Types 7/8/9 are excluded from both serial routing and race contenders.
func dedicatedEndpointSkipReason(channelType outbound.OutboundType) string {
	switch channelType {
	case outbound.OutboundTypeSystemOne:
		return "systemone channels only serve /v1/systemone"
	case outbound.OutboundTypeOpenAIDecisions:
		return "openai_decisions channels only serve /v1/decisions"
	case outbound.OutboundTypeOpenAIModeration:
		return "openai_moderations channels only serve /v1/moderations"
	}
	return ""
}
