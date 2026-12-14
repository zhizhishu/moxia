package relay

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

const clientEnvelopeKey = "relay.clientEnvelope"

type clientEnvelope struct {
	ID      string
	Created int64
	native  bool
}

func randomBase62(n int) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var buf [32]byte
	out := make([]byte, 0, n)
	for len(out) < n {
		rand.Read(buf[:])
		for _, b := range buf {
			if int(b) >= 4*len(alphabet) {
				continue
			}
			out = append(out, alphabet[int(b)%len(alphabet)])
			if len(out) == n {
				break
			}
		}
	}
	return string(out)
}

func newChatCompletionID() string   { return "chatcmpl-" + randomBase62(29) }
func newAnthropicMessageID() string { return "msg_01" + randomBase62(22) }

func newResponsesID() string {
	var b [24]byte
	rand.Read(b[:])
	return "resp_" + hex.EncodeToString(b[:])
}

func newResponseItemID() string {
	var b [12]byte
	rand.Read(b[:])
	return "msg_" + hex.EncodeToString(b[:])
}

func clientServiceTier(in inbound.InboundType, out model.Outbound, tier string) string {
	if in == inbound.InboundTypeOpenAIChat {
		switch out.(type) {
		case *openaiOutbound.ChatOutbound, *openaiOutbound.CustomChatOutbound:
			switch tier {
			case "auto", "default", "flex", "scale", "priority":
				return tier
			}
		}
	}
	return ""
}

// Only the response writer (the winner in a race) projects frames. The audit
// and the outbound adapter keep their original values.
func freezeClientEnvelope(c *gin.Context, in inbound.InboundType, out model.Outbound, resp *model.InternalLLMResponse) clientEnvelope {
	if c != nil {
		v, _ := c.Get(clientEnvelopeKey)
		if e, ok := v.(clientEnvelope); ok {
			return e
		}
	}
	var e clientEnvelope
	if resp != nil {
		e.ID, e.Created = resp.ID, resp.Created
	}
	if e.Created <= 0 {
		e.Created = time.Now().Unix()
	}
	id := e.ID
	switch in {
	case inbound.InboundTypeOpenAIChat:
		if !strings.HasPrefix(id, "chatcmpl-") || len(id) == len("chatcmpl-") {
			e.ID = newChatCompletionID()
		}
	case inbound.InboundTypeAnthropic:
		if !strings.HasPrefix(id, "msg_") || len(id) == len("msg_") ||
			strings.HasPrefix(id, "msg_moxia_") || strings.HasPrefix(id, "msg_audit_") || id == "msg_reply_guard" {
			e.ID = newAnthropicMessageID()
		}
	case inbound.InboundTypeOpenAIResponse:
		if _, same := out.(*openaiOutbound.ResponseOutbound); !same || strings.TrimSpace(id) == "" {
			e.ID = newResponsesID()
		}
	default:
		return e
	}
	e.native = id == e.ID
	if c != nil {
		c.Set(clientEnvelopeKey, e)
	}
	return e
}

// A discarded, uncommitted upstream opener is not a client response. Its ID
// must not reach a different winner or displace that winner's native cursor.
func (ra *relayAttempt) discardUnpublishedEnvelope() {
	if ra.relayRequest == nil || ra.c == nil || ra.wroteMeaningfulDownstream {
		return
	}
	v, _ := ra.c.Get(clientEnvelopeKey)
	e, ok := v.(clientEnvelope)
	if !ok {
		return
	}
	_, direct := ra.outAdapter.(*openaiOutbound.ResponseOutbound)
	if e.native || (direct && ra.inboundType == inbound.InboundTypeOpenAIResponse && !ra.responsesDowngradedToChat) {
		ra.c.Set(clientEnvelopeKey, nil)
	}
}
