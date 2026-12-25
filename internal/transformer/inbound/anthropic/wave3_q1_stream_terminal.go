package anthropic

import "github.com/zhizhishu/moxia/internal/transformer/model"

// noteNativeStopReason records that a native Messages message_delta supplied
// stop metadata. Such a stream must only finalize on a real message_stop; a
// separate trailing usage chunk (or transport EOF) must not synthesize one.
func (i *MessagesInbound) noteNativeStopReason(stream *model.InternalLLMResponse) {
	if i == nil || stream == nil {
		return
	}
	if stream.AnthropicStopReasonPresent || stream.AnthropicStopReason != nil {
		i.nativeStopReasonSeen = true
	}
}
