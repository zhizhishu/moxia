package relay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/zhizhishu/moxia/internal/relay/balancer"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func normalizeRawProtocolOptions(options RawProtocolOptions) RawProtocolOptions {
	options.Endpoint = "/" + strings.Trim(strings.TrimSpace(options.Endpoint), "/")
	if options.Name == "" {
		options.Name = strings.Trim(options.Endpoint, "/")
	}
	if options.ResponseLogNote == "" {
		options.ResponseLogNote = "response body omitted for storage"
	}
	return options
}

func isResponsesCompactRawProtocol(options RawProtocolOptions) bool {
	return strings.EqualFold(strings.TrimSpace(options.Name), "responses_compact") ||
		strings.EqualFold(strings.Trim(options.Endpoint, "/"), "responses/compact")
}

func deriveRawProtocolClientSessionInfo(payload map[string]any) clientSessionInfo {
	if len(payload) == 0 {
		return clientSessionInfo{}
	}
	if raw := rawProtocolJSONValue(payload["client_metadata"]); len(raw) > 0 {
		if info := deriveClientSessionInfoFromCodexClientMetadata(raw); info.Key != "" {
			return clientSessionInfo{
				Key:    info.Key,
				Source: "body:client_metadata" + strings.TrimPrefix(info.Source, "client_metadata"),
			}
		}
	}
	for _, key := range []string{"client_metadata", "metadata"} {
		metadata := rawProtocolStringMap(payload[key])
		if info := deriveClientSessionInfoFromMetadata(metadata); info.Key != "" {
			return clientSessionInfo{
				Key:    info.Key,
				Source: "body:" + key + strings.TrimPrefix(info.Source, "metadata"),
			}
		}
	}
	if value := normalizeRouteSessionValue(rawProtocolStringValue(payload["prompt_cache_key"])); value != "" {
		return clientSessionInfo{
			Key:    hashRouteSessionKey("prompt-cache", value),
			Source: "body:prompt_cache_key",
		}
	}
	// Stable prompt-anchor fallback (mirrors deriveMoxiaManagedPromptAnchorSessionInfo):
	// a bare client with no session identifier still keeps every turn of one conversation
	// on the same sticky slot because the anchor — model + system/instructions + the first
	// user message — does not change as the conversation's history (chat messages, or the
	// responses input array) grows, while a different conversation anchors differently.
	if info := deriveRawProtocolPromptAnchorSessionInfo(payload); info.Key != "" {
		return info
	}
	// Raw-body fingerprint fallback (mirrors deriveMoxiaManagedClientSessionInfo): with
	// no session identifier AND no prompt anchor (single-shot endpoints such as rerank /
	// moderations that carry no conversation) the balancer would otherwise pool every
	// request from the same api-key+model into one sticky slot. Hashing the whole payload
	// gives each distinct request its own slot instead — encoding/json sorts map keys, so
	// the hash is stable across a request's retries. Only reached when nothing above matched.
	if raw, err := json.Marshal(payload); err == nil && len(raw) > 0 {
		sum := sha256.Sum256(raw)
		return clientSessionInfo{
			Key:    hashRouteSessionKey(routeSessionKeyHashScope, hex.EncodeToString(sum[:16])),
			Source: routeSessionSourceRequestFingerprint,
		}
	}
	return clientSessionInfo{}
}

// deriveRawProtocolPromptAnchorSessionInfo derives the bare-client sticky-session fallback
// from a raw-protocol payload's STABLE prompt prefix — model plus the system/developer or
// responses `instructions` plus the first user message — the same anchoring the managed
// path (deriveMoxiaManagedPromptAnchorSessionInfo) and cache_hints apply. It works
// directly on the decoded map[string]any because the raw path never builds an
// InternalLLMRequest, and it understands BOTH wire shapes: the chat schema (`messages`)
// and the responses schema (`instructions` + `input`). Because the anchor does not grow
// with the conversation, every turn of one conversation hashes to the same key (so the
// bare client sticks to one channel/key) while a different conversation (different first
// user) hashes differently. Returns an empty info when no anchor content is present (e.g.
// rerank / moderations), so the caller falls back to the whole-payload fingerprint.
func deriveRawProtocolPromptAnchorSessionInfo(payload map[string]any) clientSessionInfo {
	if len(payload) == 0 {
		return clientSessionInfo{}
	}
	parts := make([]string, 0, 4)
	if modelName := strings.ToLower(rawProtocolStringValue(payload["model"])); modelName != "" {
		parts = append(parts, "model="+modelName)
	}
	if appendRawProtocolPromptAnchorSeeds(&parts, payload) == 0 {
		return clientSessionInfo{}
	}
	return clientSessionInfo{
		Key:    hashRouteSessionKey(routeSessionKeyHashScope, strings.Join(parts, "|")),
		Source: routeSessionSourceRequestFingerprint,
	}
}

// appendRawProtocolPromptAnchorSeeds appends the stable prompt-prefix anchor seeds — the
// responses `instructions`, every chat system/developer message, and the first user
// message of whichever schema the payload uses — to parts, returning how many anchor seeds
// (excluding the model) were added.
func appendRawProtocolPromptAnchorSeeds(parts *[]string, payload map[string]any) int {
	if parts == nil || len(payload) == 0 {
		return 0
	}
	added := 0
	// Responses schema: the top-level instructions string is the system/developer prompt.
	if seed := rawProtocolStringValue(payload["instructions"]); seed != "" {
		*parts = append(*parts, "instructions="+seed)
		added++
	}
	// Chat schema: messages array.
	added += appendRawProtocolChatMessageSeeds(parts, payload["messages"])
	// Responses schema: input (a plain user string, or an array of items).
	added += appendRawProtocolResponsesInputSeeds(parts, payload["input"])
	return added
}

func appendRawProtocolChatMessageSeeds(parts *[]string, value any) int {
	items, ok := value.([]any)
	if !ok {
		return 0
	}
	added := 0
	firstUserCaptured := false
	for _, raw := range items {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch role := strings.ToLower(rawProtocolStringValue(msg["role"])); role {
		case "system", "developer":
			if seed := rawProtocolContentSeed(msg["content"]); seed != "" {
				*parts = append(*parts, role+"="+seed)
				added++
			}
		case "user":
			if firstUserCaptured {
				continue
			}
			if seed := rawProtocolContentSeed(msg["content"]); seed != "" {
				*parts = append(*parts, "first_user="+seed)
				added++
				firstUserCaptured = true
			}
		}
	}
	return added
}

func appendRawProtocolResponsesInputSeeds(parts *[]string, value any) int {
	switch typed := value.(type) {
	case string:
		// Responses `input` as a plain string is the sole user turn.
		if seed := strings.TrimSpace(typed); seed != "" {
			*parts = append(*parts, "first_user="+seed)
			return 1
		}
		return 0
	case []any:
		added := 0
		firstUserCaptured := false
		for _, raw := range typed {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			// Only plain message items carry an anchorable role + content; skip tool-call
			// / reasoning / output items whose presence changes turn to turn.
			itemType := strings.ToLower(rawProtocolStringValue(item["type"]))
			if itemType != "" && itemType != "message" && itemType != "input_text" {
				continue
			}
			seed := rawProtocolResponsesItemContentSeed(item)
			if seed == "" {
				continue
			}
			switch role := strings.ToLower(rawProtocolStringValue(item["role"])); role {
			case "system", "developer":
				*parts = append(*parts, role+"="+seed)
				added++
			case "user":
				if firstUserCaptured {
					continue
				}
				*parts = append(*parts, "first_user="+seed)
				added++
				firstUserCaptured = true
			}
		}
		return added
	default:
		return 0
	}
}

// rawProtocolResponsesItemContentSeed returns a stable seed for a responses input message
// item, preferring its `content` (string or content-part array) and falling back to a
// plain `text` field.
func rawProtocolResponsesItemContentSeed(item map[string]any) string {
	if _, ok := item["content"]; ok {
		if seed := rawProtocolContentSeed(item["content"]); seed != "" {
			return seed
		}
	}
	return rawProtocolStringValue(item["text"])
}

// rawProtocolContentSeed turns a message content value into a stable string: a plain string
// is trimmed, anything else (a multimodal content-part array/object) is marshalled back to
// JSON — encoding/json sorts map keys, so the seed is deterministic across a conversation's
// turns as long as the content itself does not change.
func rawProtocolContentSeed(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
}

func rawProtocolPreviousResponseID(payload map[string]any) string {
	if len(payload) == 0 {
		return ""
	}
	return strings.TrimSpace(rawProtocolStringValue(payload["previous_response_id"]))
}

// sanitizeRawResponsesPayloadInputItemIDs applies the same history repair as the
// transformed path (openai.ShouldDropResponsesInputItemID) to the raw
// /responses/compact passthrough payload: input items whose replayed id violates
// the per-type official prefix (octopus-legacy "item_" ids) lose the id field so a
// strict upstream does not 400 the whole request. The payload is mutated in place;
// valid ids and unconstrained item types are untouched.
func sanitizeRawResponsesPayloadInputItemIDs(payload map[string]any) {
	if len(payload) == 0 {
		return
	}
	inputItems, ok := payload["input"].([]any)
	if !ok {
		return
	}
	for _, rawItem := range inputItems {
		itemObject, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		itemType, _ := itemObject["type"].(string)
		itemID, _ := itemObject["id"].(string)
		if openaiOutbound.ShouldDropResponsesInputItemID(itemType, itemID) {
			// Same retype-before-drop repair as the transformed path: an fc_
			// custom_tool_call becomes ctc_ with its suffix kept; anything else
			// still loses the id.
			if retyped := openaiOutbound.RetypeResponsesToolCallItemID(itemID, itemType); retyped != itemID && !openaiOutbound.ShouldDropResponsesInputItemID(itemType, retyped) {
				itemObject["id"] = retyped
			} else {
				delete(itemObject, "id")
			}
		}
	}
}

func prioritizeRawProtocolResponsesOwner(ctx context.Context, iter *balancer.Iterator, previousResponseID string, reqTokenID, reqUserID int) {
	if iter == nil || strings.TrimSpace(previousResponseID) == "" {
		return
	}
	owner, ok := responsesSessionOwnerWithContext(ctx, previousResponseID)
	if !ok {
		return
	}
	// Do not steer routing toward the owner's channel for a borrowed cursor.
	if !responsesSessionOwnerMatches(owner, reqTokenID, reqUserID) || responsesSessionEntryRetired(owner) {
		return
	}
	iter.PrioritizeOwnerChannel(owner.channelID)
}

func shouldForwardRawProtocolResponsesCursor(ctx context.Context, iter *balancer.Iterator, previousResponseID string, channelID int, channelKeyID int, clientSessionSource string, reqTokenID, reqUserID int) bool {
	if strings.TrimSpace(previousResponseID) == "" {
		return true
	}
	owner, ok := responsesSessionOwnerWithContext(ctx, previousResponseID)
	if !ok {
		return canTrustSessionSourceForUnknownResponsesCursor(clientSessionSource) &&
			iter != nil &&
			iter.IsStickyChannelKey(channelID, channelKeyID)
	}
	// A cursor owned by another tenant or a retired credential generation is never
	// forwarded upstream (fail-closed), and never downgraded to an unknown cursor.
	if !responsesSessionOwnerMatches(owner, reqTokenID, reqUserID) || responsesSessionEntryRetired(owner) {
		return false
	}
	return owner.channelID == channelID && owner.channelKeyID == channelKeyID
}

func rawProtocolStringMap(value any) map[string]string {
	switch typed := value.(type) {
	case map[string]string:
		return typed
	case map[string]any:
		out := make(map[string]string, len(typed))
		for key, raw := range typed {
			if str := rawProtocolStringValue(raw); str != "" {
				out[key] = str
			}
		}
		return out
	default:
		return nil
	}
}

func rawProtocolStringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	default:
		return ""
	}
}
