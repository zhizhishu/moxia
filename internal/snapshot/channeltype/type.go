// Package channeltype owns the persisted channel protocol identifier.
package channeltype

// ChannelType is shared by storage and outbound adapters without reverse imports.
type ChannelType int

// Slot 4 is permanently retired; never renumber or reuse it.
const (
	OpenAIChat       ChannelType = 0
	OpenAIResponse   ChannelType = 1
	Anthropic        ChannelType = 2
	Gemini           ChannelType = 3
	OpenAIEmbedding  ChannelType = 5
	CustomOpenAIChat ChannelType = 6
	SystemOne        ChannelType = 7
	OpenAIDecisions  ChannelType = 8
	OpenAIModeration ChannelType = 9
)
