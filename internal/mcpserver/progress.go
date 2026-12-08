package mcpserver

import (
	"context"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	progressTokenKey       = "progressToken"
	progressTotal          = 100.0
	progressStart          = 0.0
	progressComplete       = 100.0
	progressHeartbeatStep  = 10.0
	progressHeartbeatLimit = 90.0
	progressSendTimeout    = 5 * time.Second
)

// progressHeartbeatEvery is the production heartbeat cadence. Tests construct
// reporters with a shorter interval instead of waiting five seconds.
const progressHeartbeatEvery = 5 * time.Second

// progressNotifier is the narrow SDK surface used by the reporter. The concrete
// *mcp.ServerSession implements it via NotifyProgress.
type progressNotifier interface {
	NotifyProgress(context.Context, *mcp.ProgressNotificationParams) error
}

// progressReporter heartbeats a provided MCP progress token while an image call
// runs. Progress rises in bounded steps to a liveness ceiling, then keeps
// sending that same capped value every interval until the call stops: 90 is a
// placeholder ceiling, not a measured upstream percentage. It never claims
// completion: complete is only called for successful tool results, and
// errors/cancellation just stop the heartbeats.
type progressReporter struct {
	notifier progressNotifier
	token    any
	label    string
	interval time.Duration

	stopCh   chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	sendMu   sync.Mutex
	finished bool
}

func newProgressReporter(ctx context.Context, notifier progressNotifier, token any, label string, interval time.Duration) *progressReporter {
	if notifier == nil {
		return nil
	}
	if interval <= 0 {
		interval = progressHeartbeatEvery
	}
	reporter := &progressReporter{
		notifier: notifier,
		token:    token,
		label:    label,
		interval: interval,
		stopCh:   make(chan struct{}),
		done:     make(chan struct{}),
	}
	go reporter.run(ctx)
	return reporter
}

func (p *progressReporter) run(ctx context.Context) {
	defer close(p.done)
	if err := p.send(ctx, progressStart, p.label+" started"); err != nil {
		return
	}
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	progress := progressStart
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.stopCh:
			return
		case <-ticker.C:
			if progress < progressHeartbeatLimit {
				progress += progressHeartbeatStep
				if progress > progressHeartbeatLimit {
					progress = progressHeartbeatLimit
				}
			}
			// At the ceiling the value intentionally stays put while the
			// notification itself keeps firing. The message must not suggest a
			// measured percentage: it only reports that the call is still alive
			// and waiting for its result.
			message := p.label + " still running"
			if progress >= progressHeartbeatLimit {
				message = p.label + " still running; waiting for the upstream call to finish"
			}
			if err := p.send(ctx, progress, message); err != nil {
				return
			}
		}
	}
}

func (p *progressReporter) send(ctx context.Context, progress float64, message string) error {
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	if p.finished {
		return nil
	}
	return p.sendLocked(ctx, progress, message)
}

func (p *progressReporter) sendLocked(ctx context.Context, progress float64, message string) error {
	sendCtx, cancel := context.WithTimeout(ctx, progressSendTimeout)
	defer cancel()
	return p.notifier.NotifyProgress(sendCtx, &mcp.ProgressNotificationParams{
		ProgressToken: p.token,
		Progress:      progress,
		Total:         progressTotal,
		Message:       message,
	})
}

// stop terminates the heartbeat goroutine and waits until it can no longer
// write. It is safe to call multiple times and concurrently with complete.
func (p *progressReporter) stop() {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() { close(p.stopCh) })
	<-p.done
}

// complete stops heartbeats and sends the single terminal 100/100 notification.
// Callers must invoke it only for a successful tool result. If the notification
// cannot be delivered, nothing is retried and no success is claimed elsewhere.
func (p *progressReporter) complete(ctx context.Context, message string) {
	if p == nil {
		return
	}
	p.stop()
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	if p.finished {
		return
	}
	p.finished = true
	_ = p.sendLocked(ctx, progressComplete, message)
}

// progressToken reports whether the caller supplied a progress token. Presence,
// not truthiness, decides: 0 and "" are valid SDK tokens (the SDK supports int
// and string values), while an absent key or explicit null is not a token.
func progressToken(params *mcp.CallToolParamsRaw) (any, bool) {
	if params == nil || params.Meta == nil {
		return nil, false
	}
	token, ok := params.Meta[progressTokenKey]
	if !ok || token == nil {
		return nil, false
	}
	return token, true
}

// startImageProgress creates a reporter only when the caller asked for progress.
// The no-token path stays completely goroutine-free.
func startImageProgress(ctx context.Context, req *mcp.CallToolRequest, edit bool) *progressReporter {
	if req == nil || req.Session == nil {
		return nil
	}
	token, ok := progressToken(req.Params)
	if !ok {
		return nil
	}
	label := "image generation"
	if edit {
		label = "image edit"
	}
	return newProgressReporter(ctx, req.Session, token, label, progressHeartbeatEvery)
}
