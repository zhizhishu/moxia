package relay

import "time"

// toolCallCompletionFallback is the compatibility timer that gives a conforming
// Responses provider a short chance to deliver the authoritative completion
// event after output_item.done before the relay synthesizes one.
type toolCallCompletionFallback struct {
	timer *time.Timer
	c     <-chan time.Time
}

func newToolCallCompletionFallback() *toolCallCompletionFallback {
	return &toolCallCompletionFallback{}
}

func (f *toolCallCompletionFallback) arm() {
	if f.timer == nil {
		f.timer = time.NewTimer(toolCallCompletionGracePeriod)
		f.c = f.timer.C
		return
	}
	if !f.timer.Stop() {
		select {
		case <-f.timer.C:
		default:
		}
	}
	f.timer.Reset(toolCallCompletionGracePeriod)
	f.c = f.timer.C
}

func (f *toolCallCompletionFallback) disarm() {
	if f.timer == nil {
		return
	}
	if !f.timer.Stop() {
		select {
		case <-f.timer.C:
		default:
		}
	}
	f.c = nil
}
