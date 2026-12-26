package relay

import (
	"context"
	"errors"
	"net/http"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
)

// Only the sweep owner updates these maps, including settled race losers.
// Key IDs are unique; a replacement in the same row has a new generation.
type authKeyRef struct{ channel, id, generation int }

type authSweep struct {
	refused   map[authKeyRef]bool
	transient map[authKeyRef]bool
}

func upstreamAuthStatus(err error) bool {
	up := upstreamErrorOf(err)
	return up != nil && (up.statusCode == http.StatusUnauthorized || up.statusCode == http.StatusForbidden)
}

func terminalAuthRefusal(err error) bool {
	return upstreamAuthStatus(err) && judgeFailureEvidence(err, 0, false, false).Category != errorjudge.CategoryAuth
}

func (m *RelayMetrics) recordKeyFailure(key dbmodel.ChannelKey, status int, at int64, err error, d errorjudge.Decision) {
	auth := upstreamAuthStatus(err) && d.Category == errorjudge.CategoryAuth
	_ = op.ChannelKeyRecordFailure(key, status, at, auth)
	if m == nil || key.ID <= 0 {
		return
	}
	k := authKeyRef{key.ChannelID, key.ID, key.CredentialGeneration}
	delete(m.authSweep.transient, k)
	if auth {
		if m.authSweep.refused == nil {
			m.authSweep.refused = make(map[authKeyRef]bool)
		}
		m.authSweep.refused[k] = true
	} else if d.Rescue && !isClientAbortError(err) {
		if m.authSweep.transient == nil {
			m.authSweep.transient = make(map[authKeyRef]bool)
		}
		m.authSweep.transient[k] = true
	}
}

var errRetryableSibling = errors.New("different upstream candidate reported a retryable failure")

// Preserve a real 429/5xx/timeout from a different key, independent of result
// arrival order. If all keys have now rejected auth, no rescue clock starts.
func (m *RelayMetrics) rescueCause(ctx context.Context, last error) error {
	if m != nil && len(m.authSweep.transient) > 0 && upstreamAuthStatus(last) && !terminalAuthRefusal(last) {
		for ref := range m.authSweep.transient {
			ch, err := op.ChannelGet(ref.channel, ctx)
			if err != nil || ch == nil || !ch.Enabled {
				continue
			}
			for _, k := range ch.Keys {
				if k.Enabled && k.ID == ref.id && k.CredentialGeneration == ref.generation && !m.authRefused(k) {
					return errRetryableSibling
				}
			}
		}
	}
	return last
}

func (m *RelayMetrics) authRefused(key dbmodel.ChannelKey) bool {
	return (m != nil && m.authSweep.refused[authKeyRef{key.ChannelID, key.ID, key.CredentialGeneration}]) ||
		(key.LastAuthErrorAt > 0 && time.Since(time.Unix(key.LastAuthErrorAt, 0)) < dbmodel.ChannelKeyAuthErrorCooldown)
}

// Filter before selecting the ready/last-resort sets; a quarantined key must
// neither reappear nor hide a briefly cooling but otherwise viable sibling.
func (m *RelayMetrics) withoutAuthRefusals(ch *dbmodel.Channel) *dbmodel.Channel {
	for i, k := range ch.Keys {
		if !m.authRefused(k) {
			continue
		}
		next := *ch
		next.Keys = append([]dbmodel.ChannelKey(nil), ch.Keys[:i]...)
		for _, k := range ch.Keys[i+1:] {
			if !m.authRefused(k) {
				next.Keys = append(next.Keys, k)
			}
		}
		return &next
	}
	return ch
}
