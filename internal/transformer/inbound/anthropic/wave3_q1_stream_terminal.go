package anthropic

import (
	"encoding/json"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// A missing key keeps this struct zero; JSON null calls UnmarshalJSON.
type deltaStopSequence struct {
	Present bool
	Value   *string
}

func (s *deltaStopSequence) UnmarshalJSON(raw []byte) error {
	s.Present = true
	return json.Unmarshal(raw, &s.Value)
}

func (s deltaStopSequence) MarshalJSON() ([]byte, error) {
	return EncodeJSONNoHTMLEscape(s.Value)
}

// noteNativeStopReason records that a native Messages message_delta supplied
// stop metadata. Such a stream must only finalize on a real message_stop; a
// separate trailing usage chunk (or transport EOF) must not synthesize one.
func (i *MessagesInbound) noteNativeStopReason(stream *model.InternalLLMResponse) {
	if i == nil || stream == nil {
		return
	}
	if stream.AnthropicStopSequencePresent || stream.AnthropicStopSequence != nil {
		i.stopSequence = deltaStopSequence{Present: true, Value: stream.AnthropicStopSequence}
		i.nativeStopReasonSeen = true
	}
	if stream.AnthropicStopReasonPresent || stream.AnthropicStopReason != nil {
		i.nativeStopReasonSeen = true
	}
}
