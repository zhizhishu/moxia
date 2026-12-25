package relay

import (
	"github.com/zhizhishu/moxia/internal/transformer/model"
	authropicOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/authropic"
)

// messagesTerminal tracks completion of a real upstream Anthropic Messages
// stream. Only an actual message_stop event completes the turn; a bare EOF, a
// message_delta stop_reason, an error event, or a transport [DONE] sentinel is
// never a substitute. Non-Messages upstream adapters keep their existing
// protocol terminal rules untouched.
type messagesTerminal struct {
	active          bool
	messageStopSeen bool
	errorSeen       bool
	stopReasonSeen  bool
}

func newMessagesTerminal(ra *relayAttempt, outAdapter model.Outbound) *messagesTerminal {
	if ra == nil {
		return &messagesTerminal{}
	}
	if _, ok := outAdapter.(*authropicOutbound.MessageOutbound); !ok {
		return &messagesTerminal{}
	}
	return &messagesTerminal{active: true}
}

// Observe feeds one classified upstream SSE event to the terminal tracker.
func (t *messagesTerminal) Observe(eventType string, class streamEventClass) {
	if t == nil || !t.active {
		return
	}
	switch class.eventType {
	case "message_stop":
		t.messageStopSeen = true
	case "message_delta":
		t.stopReasonSeen = true
	case "error":
		t.errorSeen = true
	}
}

// Complete reports whether the upstream delivered a real message_stop.
func (t *messagesTerminal) Complete() bool {
	return t != nil && t.active && t.messageStopSeen && !t.errorSeen
}
