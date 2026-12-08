package relay

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// internalStreamHasThinkingSignature reports whether a transformed upstream chunk
// carries a reasoning signature. A display:"omitted" thinking block is
// signature-only (thinking:"" + signature), so it has no visible text for
// internalStreamHasMeaningfulResponse to notice. The forced non-stream aggregate
// path must still treat it as real content: otherwise a signature-only Anthropic
// stream that ends without the message_stop envelope can be rejected as an
// empty upstream response and its thinking block would never be delivered.
func internalStreamHasThinkingSignature(resp *model.InternalLLMResponse) bool {
	if resp == nil {
		return false
	}
	for _, choice := range resp.Choices {
		for _, msg := range []*model.Message{choice.Message, choice.Delta} {
			if msg == nil {
				continue
			}
			if sig := msg.ReasoningSignature; sig != nil && strings.TrimSpace(*sig) != "" {
				return true
			}
		}
	}
	return false
}

// internalStreamHasMeaningfulResponseOrSignature extends the shared meaningfulness
// check with the signature-only thinking case without changing that check's
// existing semantics for every other relay path.
func internalStreamHasMeaningfulResponseOrSignature(resp *model.InternalLLMResponse) bool {
	return internalStreamHasMeaningfulResponse(resp) || internalStreamHasThinkingSignature(resp)
}
