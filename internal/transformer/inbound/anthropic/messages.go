package anthropic

import (
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// The redacted_thinking marker helpers moved to
// internal/transformer/model/reasoning_signature.go so every transformer shares one
// source-tagging scheme (model.EncodeRedactedThinkingSignature / IsRedactedThinkingSignature / …).

type MessagesInbound struct {
	// Stream state tracking
	hasStarted                bool
	hasTextContentStarted     bool
	hasThinkingContentStarted bool
	hasToolContentStarted     bool
	hasFinished               bool
	messageStopped            bool
	nativeStopReasonSeen      bool
	messageID                 string
	modelName                 string
	contentIndex              int64
	stopReason                *string
	stopSequence              deltaStopSequence
	toolCallIndices           map[int]bool // Track which tool call indices we've seen
	// toolCallBlockIndex maps an upstream tool_call index to the Anthropic content-block index
	// its tool_use occupies, so interleaved/parallel argument deltas are routed to the correct
	// block instead of the latest one.
	toolCallBlockIndex map[int]int64
	inputToken         int64

	// Stream chunks storage for aggregation
	streamChunks []*model.InternalLLMResponse
	// storedResponse stores the non-stream response
	storedResponse *model.InternalLLMResponse
}

// ResetStreamAggregation drops all per-response streaming/aggregation state so this
// adapter can transform a fresh upstream attempt without leaking the previous one's
// chunks. The forced non-stream aggregate path shares one inbound adapter across every
// channel/key retry; a failed attempt that produced partial content would otherwise be
// concatenated into the successful failover attempt's aggregated body. The zero value
// equals a freshly constructed &MessagesInbound{} and TransformRequest keeps no
// request-level state on the adapter, so resetting to zero is a complete, safe restart.
func (i *MessagesInbound) ResetStreamAggregation() {
	*i = MessagesInbound{}
}
