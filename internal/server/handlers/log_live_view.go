package handlers

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
)

const liveViewBatchSize = 64

type liveViewFrame struct {
	Epoch       string                `json:"epoch"`
	Watermark   uint64                `json:"watermark"`
	Kind        string                `json:"kind"`
	ServerNowMs int64                 `json:"server_now_ms"`
	Rows        []*relay.RequestState `json:"rows,omitempty"`
	Evicted     []uint64              `json:"evicted,omitempty"`
}

// Watermarks number only frames from THIS authorized view, never global
// traffic. Reconnect always starts a fresh epoch and replacement snapshot.
func streamScopedLiveView(c *gin.Context, ctx context.Context, viewer *liveStreamViewer, filter model.RelayLogScope) {
	admin, owner := viewer.isAdmin, viewer.userID
	matches := func(s *relay.RequestState) bool {
		if !admin && s.UserID != owner {
			return false
		}
		metadata := model.RelayLog{UserID: s.UserID, APIKeyID: s.APIKeyID, RequestEndpoint: s.Endpoint, RequestModelName: s.Model}
		return op.RelayLogMatchesScope(metadata, &filter)
	}
	rows, updates := relay.SubscribeLiveView(ctx, matches)
	defer relay.UnsubscribeRequestState(updates)
	epoch := uuid.NewString()
	var seq uint64
	send := func(kind string, states []*relay.RequestState, evicted []uint64) bool {
		alive, changed := viewer.observe(ctx)
		if !alive || changed {
			_ = writeLogStreamEvent(c, "resync")
			return false
		}
		projected := make([]*relay.RequestState, 0, len(states))
		for _, s := range states {
			projected = append(projected, relay.RedactRequestState(s, admin))
		}
		seq++
		data, err := json.Marshal(liveViewFrame{epoch, seq, kind, time.Now().UnixMilli(), projected, evicted})
		return err == nil && writeLogStreamData(c, data)
	}
	if !send("reset", nil, nil) {
		return
	}
	for len(rows) > 0 {
		n := min(len(rows), liveViewBatchSize)
		if !send("snapshot", rows[:n], nil) {
			return
		}
		rows = rows[n:]
	}
	if !send("ready", nil, nil) {
		return
	}
	heartbeat := time.NewTicker(relayLogLiveHeartbeatInterval)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if !send("clock", nil, nil) {
				return
			}
		case first, ok := <-updates:
			if !ok {
				return
			}
			batch := make([]*relay.RequestState, 0, liveViewBatchSize)
			var evicted []uint64
			frame := first
		drain:
			for {
				if frame.Reset {
					_ = writeLogStreamEvent(c, "resync")
					return
				}
				if s := frame.State; s != nil {
					if s.RemovedFromLiveView() {
						evicted = append(evicted, s.ID)
					} else {
						batch = append(batch, s)
					}
				}
				if len(batch)+len(evicted) >= liveViewBatchSize {
					break
				}
				select {
				case frame, ok = <-updates:
					if !ok {
						return
					}
				default:
					break drain
				}
			}
			if !send("delta", batch, evicted) {
				return
			}
		}
	}
}
