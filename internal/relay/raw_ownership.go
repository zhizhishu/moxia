package relay

import (
	"context"
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// rawResponsesOwnershipInput is the immutable input set for one raw ownership
// evaluation. All session/owner lookup happens exactly once per evaluation.
type rawResponsesOwnershipInput struct {
	ctx                 context.Context
	previousResponseID  string
	storeDisabled       bool
	hasEncryptedContent bool
	channelID           int
	channelKeyID        int
	clientSessionSource string
	stickyMatches       bool
	canTrustSticky      bool
	reqTokenID          int
	reqUserID           int
	compact             bool
	rawCompactEligible  bool
}

// rawResponsesOwnershipDecision is the single immutable ownership verdict for
// one candidate/attempt. Neither the attempt nor the passthrough helpers may
// re-run ownership lookups or overturn these fields.
type rawResponsesOwnershipDecision struct {
	PreviousResponseID string
	OwnerFound         bool
	Owner              responsesSessionEntry
	TenantMatches      bool
	Retired            bool

	PassthroughFallbackReason string
	PassthroughStripEncrypted bool

	CompactFallbackReason string
	CompactStripEncrypted bool
	ForwardCompactCursor  bool
	RawCompactAllowed     bool
}

func evaluateRawResponsesOwnership(in rawResponsesOwnershipInput) rawResponsesOwnershipDecision {
	d := rawResponsesOwnershipDecision{PreviousResponseID: strings.TrimSpace(in.previousResponseID)}
	if d.PreviousResponseID != "" {
		d.Owner, d.OwnerFound = responsesSessionOwnerWithContext(in.ctx, d.PreviousResponseID)
	}
	if d.OwnerFound {
		d.TenantMatches = responsesSessionOwnerMatches(d.Owner, in.reqTokenID, in.reqUserID)
		d.Retired = responsesSessionEntryRetired(d.Owner)
	}

	// Regular never-Responses raw passthrough fallback: cursor/encrypted content
	// ownership decides whether the original bytes may be forwarded untouched.
	if d.PreviousResponseID != "" {
		switch {
		case d.OwnerFound && d.Retired:
			d.PassthroughFallbackReason = "retired_session_cursor"
			d.PassthroughStripEncrypted = in.hasEncryptedContent
		case d.OwnerFound && !d.TenantMatches:
			d.PassthroughFallbackReason = "foreign_session_cursor_owner"
			d.PassthroughStripEncrypted = in.hasEncryptedContent
		case d.TenantMatches:
			source := strings.TrimSpace(d.Owner.source)
			if strings.EqualFold(source, responseSessionSourceChat) ||
				(source == "" && looksLikeChatCompletionID(d.PreviousResponseID)) {
				d.PassthroughFallbackReason = "chat_sourced_session_cursor"
				d.PassthroughStripEncrypted = false
			} else if in.channelID != d.Owner.channelID || in.channelKeyID != d.Owner.channelKeyID {
				d.PassthroughFallbackReason = "session_cursor_channel_key_mismatch"
				d.PassthroughStripEncrypted = in.hasEncryptedContent
			}
		case in.storeDisabled || !in.canTrustStickyForUnknown():
			d.PassthroughFallbackReason = "unknown_session_cursor"
			d.PassthroughStripEncrypted = false
		}
	}

	// /responses/compact raw endpoint ownership. Unknown cursors stay on the raw
	// path (round-6 compact contract); known foreign/retired/mismatched owners
	// fall back and strip opaque encrypted content.
	if in.compact {
		if d.PreviousResponseID != "" && d.OwnerFound {
			switch {
			case !d.TenantMatches:
				d.CompactFallbackReason = "foreign_session_cursor_owner"
			case d.Retired:
				d.CompactFallbackReason = "retired_session_cursor"
			case in.channelID != d.Owner.channelID:
				d.CompactFallbackReason = "session_cursor_channel_mismatch"
			case in.channelKeyID != 0 && in.channelKeyID != d.Owner.channelKeyID:
				d.CompactFallbackReason = "session_cursor_key_mismatch"
			}
		}
		d.CompactStripEncrypted = d.CompactFallbackReason != ""
		d.RawCompactAllowed = in.rawCompactEligible && d.CompactFallbackReason == ""
		switch {
		case d.PreviousResponseID == "":
			d.ForwardCompactCursor = true
		case !d.OwnerFound:
			d.ForwardCompactCursor = canTrustSessionSourceForUnknownResponsesCursor(in.clientSessionSource) && in.stickyMatches
		case !d.TenantMatches || d.Retired:
			d.ForwardCompactCursor = false
		default:
			d.ForwardCompactCursor = in.channelID == d.Owner.channelID && in.channelKeyID == d.Owner.channelKeyID
		}
		if d.CompactFallbackReason != "" {
			d.ForwardCompactCursor = false
		}
	}
	return d
}

// canTrustStickyForUnknown is split out so the evaluator stays a pure decision
// over its input snapshot.
func (in rawResponsesOwnershipInput) canTrustStickyForUnknown() bool {
	return in.canTrustSticky
}

// rawResponsesOwnership returns the cached immutable ownership decision for this
// attempt. The raw request body and channel/key identity are fixed for an
// attempt, so every caller sees the same verdict.
func (ra *relayAttempt) rawResponsesOwnership() rawResponsesOwnershipDecision {
	if ra == nil {
		return rawResponsesOwnershipDecision{}
	}
	ra.rawOwnershipOnce.Do(func() {
		if ra.internalRequest == nil || ra.channel == nil {
			return
		}
		previous, storeDisabled, hasEncrypted := rawPassthroughSessionProbe(ra.internalRequest.RawRequest)
		ra.rawOwnership = evaluateRawResponsesOwnership(rawResponsesOwnershipInput{
			ctx:                 ra.context(),
			previousResponseID:  previous,
			storeDisabled:       storeDisabled,
			hasEncryptedContent: hasEncrypted,
			channelID:           ra.channel.ID,
			channelKeyID:        ra.usedKey.ID,
			clientSessionSource: ra.clientSessionSource,
			canTrustSticky:      ra.canTrustStickyForUnknownResponsesCursor(),
			reqTokenID:          ra.apiKeyID,
			reqUserID:           ra.userID,
		})
	})
	return ra.rawOwnership
}

// rawCompactOwnershipDecision computes the one immutable decision for a raw
// /responses/compact candidate. Callers in the candidate loop compute this once
// and pass it down; the attempt must consume it without re-evaluating.
func rawCompactOwnershipDecision(ctx context.Context, options RawProtocolOptions, payload map[string]any, channelID, channelKeyID int, clientSessionSource string, stickyMatches bool, reqTokenID, reqUserID int, channel *dbmodel.Channel) rawResponsesOwnershipDecision {
	return evaluateRawResponsesOwnership(rawResponsesOwnershipInput{
		ctx:                 ctx,
		previousResponseID:  rawProtocolPreviousResponseID(payload),
		channelID:           channelID,
		channelKeyID:        channelKeyID,
		clientSessionSource: clientSessionSource,
		stickyMatches:       stickyMatches,
		reqTokenID:          reqTokenID,
		reqUserID:           reqUserID,
		compact:             true,
		rawCompactEligible:  rawCompactPassthroughActive(options, channel),
	})
}

func cloneRawJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = cloneRawJSONValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = cloneRawJSONValue(item)
		}
		return out
	default:
		return value
	}
}
