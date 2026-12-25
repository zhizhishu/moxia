package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const codexTurnStateHeader = "x-codex-turn-state"
const codexTurnStateProtocolResponses = "openai_responses"

var (
	codexTurnStateTTL        = 5 * time.Minute
	codexTurnStateMaxEntries = 1024
	codexTurnStateNow        = time.Now
)

type codexTurnStateScope struct {
	userID               int
	apiKeyID             int
	sessionKey           string
	turnID               string
	channelID            int
	channelKeyID         int
	credentialGeneration int
	origin               string
	protocol             string
}

func (s codexTurnStateScope) valid() bool {
	return s.userID > 0 &&
		s.apiKeyID > 0 &&
		strings.TrimSpace(s.sessionKey) != "" &&
		strings.TrimSpace(s.turnID) != "" &&
		s.channelID > 0 &&
		s.channelKeyID > 0 &&
		s.credentialGeneration > 0 &&
		strings.TrimSpace(s.origin) != "" &&
		strings.TrimSpace(s.protocol) != ""
}

func (s codexTurnStateScope) key() string {
	return fmt.Sprintf("%d\x00%d\x00%s\x00%s\x00%d\x00%d\x00%d\x00%s\x00%s",
		s.userID, s.apiKeyID, s.sessionKey, s.turnID, s.channelID, s.channelKeyID, s.credentialGeneration, s.origin, s.protocol)
}

func codexTurnStateOrigin(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host)
}

type codexTurnStateEntry struct {
	value      string
	expiresAt  time.Time
	generation int
}

var codexTurnStateStore = struct {
	sync.Mutex
	items map[string]codexTurnStateEntry
}{
	items: make(map[string]codexTurnStateEntry),
}

func resetCodexTurnStateStoreForTest() {
	codexTurnStateStore.Lock()
	codexTurnStateStore.items = make(map[string]codexTurnStateEntry)
	codexTurnStateStore.Unlock()
}

func codexTurnStateLookup(scope codexTurnStateScope) (string, bool) {
	if !scope.valid() {
		return "", false
	}
	now := codexTurnStateNow()
	codexTurnStateStore.Lock()
	defer codexTurnStateStore.Unlock()
	key := scope.key()
	entry, ok := codexTurnStateStore.items[key]
	if !ok {
		return "", false
	}
	if !selectedCredentialStillCurrent(scope.channelID, scope.channelKeyID, scope.credentialGeneration) {
		delete(codexTurnStateStore.items, key)
		return "", false
	}
	if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
		delete(codexTurnStateStore.items, scope.key())
		return "", false
	}
	if entry.generation != scope.credentialGeneration {
		delete(codexTurnStateStore.items, scope.key())
		return "", false
	}
	return entry.value, true
}

func codexTurnStatePut(scope codexTurnStateScope, value string) {
	value = strings.TrimSpace(value)
	if !scope.valid() || value == "" {
		return
	}
	now := codexTurnStateNow()
	codexTurnStateStore.Lock()
	defer codexTurnStateStore.Unlock()
	for key, entry := range codexTurnStateStore.items {
		if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
			delete(codexTurnStateStore.items, key)
		}
	}
	key := scope.key()
	if _, exists := codexTurnStateStore.items[key]; !exists && codexTurnStateMaxEntries > 0 && len(codexTurnStateStore.items) >= codexTurnStateMaxEntries {
		oldestKey := ""
		var oldest time.Time
		for candidate, entry := range codexTurnStateStore.items {
			if oldestKey == "" || entry.expiresAt.Before(oldest) {
				oldestKey, oldest = candidate, entry.expiresAt
			}
		}
		if oldestKey != "" {
			delete(codexTurnStateStore.items, oldestKey)
		}
	}
	codexTurnStateStore.items[key] = codexTurnStateEntry{
		value:      value,
		expiresAt:  now.Add(codexTurnStateTTL),
		generation: scope.credentialGeneration,
	}
}

func codexTurnStatePrincipalActive(userID, apiKeyID int) bool {
	if userID <= 0 || apiKeyID <= 0 {
		return false
	}
	key, err := op.APIKeyGet(apiKeyID, context.Background())
	if err != nil || key.UserID != userID || !key.Enabled || key.IsRevoked() {
		return false
	}
	user, err := op.UserGet(userID)
	if err != nil || !user.IsActive() {
		return false
	}
	return true
}

func codexTurnStateCommit(scope codexTurnStateScope, value string) {
	value = strings.TrimSpace(value)
	if value == "" || !scope.valid() {
		return
	}
	if !selectedCredentialStillCurrent(scope.channelID, scope.channelKeyID, scope.credentialGeneration) {
		return
	}
	if !codexTurnStatePrincipalActive(scope.userID, scope.apiKeyID) {
		return
	}
	codexTurnStatePut(scope, value)
}

func trustedCodexTurnStateSessionSource(source string) bool {
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "" || strings.Contains(source, "installation") {
		return false
	}
	switch {
	case strings.HasPrefix(source, "header:"):
		switch strings.TrimPrefix(source, "header:") {
		case "session_id", "session-id", "x-session-id",
			"ah-thread-id", "x-amp-thread-id",
			"conversation_id", "conversation-id", "x-conversation-id":
			return true
		}
		return false
	case strings.HasPrefix(source, "client_metadata:"), strings.HasPrefix(source, "body:client_metadata:"):
		return true
	case strings.HasPrefix(source, "metadata:"):
		switch strings.TrimPrefix(source, "metadata:") {
		case "session_id", "sessionid", "thread_id", "threadid", "conversation_id", "conversationid":
			return true
		}
		return false
	default:
		return false
	}
}

func codexTurnStateTurnID(headers http.Header, clientMetadata json.RawMessage) string {
	var metadata map[string]any
	if headers != nil {
		if raw := strings.TrimSpace(headers.Get("X-Codex-Turn-Metadata")); raw != "" {
			metadata = decodeCodexTurnMetadata(raw)
		}
	}
	if len(metadata) == 0 && len(clientMetadata) > 0 {
		client := decodeCodexClientMetadata(clientMetadata)
		if raw := metadataStringValue(client, codexMetadataTurnMetadata); raw != "" {
			metadata = decodeCodexTurnMetadata(raw)
		}
	}
	for _, key := range []string{"turn_id", "root_turn_id"} {
		if value := metadataStringValue(metadata, key); value != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (ra *relayAttempt) codexTurnStateScope() (codexTurnStateScope, bool) {
	if ra == nil || ra.channel == nil || ra.usedKey.ID == 0 || ra.apiKeyID <= 0 || ra.userID <= 0 {
		return codexTurnStateScope{}, false
	}
	// The turn-state contract belongs to the OpenAI Responses wire protocol.
	// Chat channels (including cloak.shape=codex) and a Responses attempt that
	// downgraded to Chat must never load or commit it.
	if ra.channel.Type != outbound.OutboundTypeOpenAIResponse || ra.responsesDowngradedToChat {
		return codexTurnStateScope{}, false
	}
	origin := codexTurnStateOrigin(channelOutboundBaseURL(ra.channel, ra.internalRequest))
	if origin == "" {
		return codexTurnStateScope{}, false
	}
	var headers http.Header
	if ra.c != nil && ra.c.Request != nil {
		headers = ra.c.Request.Header
	}
	var clientMetadata json.RawMessage
	if ra.internalRequest != nil {
		clientMetadata = ra.internalRequest.ClientMetadata
	}
	sessionKey := strings.TrimSpace(ra.clientSessionKey)
	source := strings.TrimSpace(ra.clientSessionSource)
	if sessionKey == "" || !trustedCodexTurnStateSessionSource(source) {
		info := deriveClientSessionInfo(headers, ra.internalRequest)
		if info.Key != "" {
			sessionKey, source = info.Key, info.Source
		}
	}
	if sessionKey == "" || !trustedCodexTurnStateSessionSource(source) {
		return codexTurnStateScope{}, false
	}
	scope := codexTurnStateScope{
		userID:               ra.userID,
		apiKeyID:             ra.apiKeyID,
		sessionKey:           sessionKey,
		turnID:               codexTurnStateTurnID(headers, clientMetadata),
		channelID:            ra.channel.ID,
		channelKeyID:         ra.usedKey.ID,
		credentialGeneration: channelKeyCredentialGeneration(ra.channel, ra.usedKey),
		origin:               origin,
		protocol:             codexTurnStateProtocolResponses,
	}
	if !scope.valid() {
		return codexTurnStateScope{}, false
	}
	return scope, true
}

func rawCodexTurnStateScope(c *gin.Context, payload map[string]any, channel *dbmodel.Channel, channelKeyID int, channelKey string, metrics *rawProtocolRelayMetrics, clientSessionKey string, options RawProtocolOptions, targetURL string) (codexTurnStateScope, bool) {
	if channel == nil || channel.ID <= 0 || channelKeyID <= 0 {
		return codexTurnStateScope{}, false
	}
	// Raw protocol shares one channel across many endpoints. Turn-state is only
	// valid for the Responses compact contract, never for completions/audio/etc.
	if !isResponsesCompactRawProtocol(options) {
		return codexTurnStateScope{}, false
	}
	origin := codexTurnStateOrigin(targetURL)
	if origin == "" {
		return codexTurnStateScope{}, false
	}
	apiKeyID, userID := 0, 0
	if metrics != nil {
		apiKeyID, userID = metrics.APIKeyID, metrics.UserID
	} else if c != nil {
		apiKeyID, userID = c.GetInt("api_key_id"), c.GetInt("user_id")
	}
	if apiKeyID <= 0 || userID <= 0 {
		return codexTurnStateScope{}, false
	}
	var headers http.Header
	var clientMetadata json.RawMessage
	if c != nil && c.Request != nil {
		headers = c.Request.Header
	}
	if payload != nil {
		clientMetadata = rawProtocolJSONValue(payload["client_metadata"])
	}
	session := deriveClientSessionInfo(headers, nil)
	if session.Key == "" && payload != nil {
		session = deriveRawProtocolClientSessionInfo(payload)
	}
	if session.Key == "" && clientSessionKey != "" {
		session = clientSessionInfo{Key: clientSessionKey}
	}
	if session.Key == "" || !trustedCodexTurnStateSessionSource(session.Source) {
		return codexTurnStateScope{}, false
	}
	key := dbmodel.ChannelKey{ID: channelKeyID, ChannelKey: channelKey}
	found := false
	for _, candidate := range channel.Keys {
		if candidate.ID == channelKeyID || (channelKeyID == 0 && candidate.ChannelKey == channelKey) {
			key = candidate
			found = true
			break
		}
	}
	if !found && len(channel.Keys) > 0 {
		return codexTurnStateScope{}, false
	}
	scope := codexTurnStateScope{
		userID:               userID,
		apiKeyID:             apiKeyID,
		sessionKey:           session.Key,
		turnID:               codexTurnStateTurnID(headers, clientMetadata),
		channelID:            channel.ID,
		channelKeyID:         channelKeyID,
		credentialGeneration: channelKeyCredentialGeneration(channel, key),
		origin:               origin,
		protocol:             codexTurnStateProtocolResponses,
	}
	if !scope.valid() {
		return codexTurnStateScope{}, false
	}
	return scope, true
}

func (ra *relayAttempt) applyCodexTurnStateHeader(req *http.Request) {
	if req == nil {
		return
	}
	req.Header.Del(codexTurnStateHeader)
	if ra == nil {
		return
	}
	scope, ok := ra.codexTurnStateScope()
	if !ok {
		return
	}
	if value, found := codexTurnStateLookup(scope); found && value != "" {
		req.Header.Set(codexTurnStateHeader, value)
	}
}

func applyRawCodexTurnStateHeader(req *http.Request, scope codexTurnStateScope, ok bool) {
	if req == nil {
		return
	}
	req.Header.Del(codexTurnStateHeader)
	if !ok {
		return
	}
	if value, found := codexTurnStateLookup(scope); found && value != "" {
		req.Header.Set(codexTurnStateHeader, value)
	}
}

func (ra *relayAttempt) stageCodexTurnStateFromResponse(resp *http.Response) {
	if ra == nil {
		return
	}
	ra.codexTurnStateStaged = ""
	if resp == nil {
		return
	}
	ra.codexTurnStateStaged = strings.TrimSpace(resp.Header.Get(codexTurnStateHeader))
}

func (ra *relayAttempt) commitCodexTurnState() {
	if ra == nil || strings.TrimSpace(ra.codexTurnStateStaged) == "" {
		return
	}
	scope, ok := ra.codexTurnStateScope()
	if !ok {
		return
	}
	codexTurnStateCommit(scope, ra.codexTurnStateStaged)
}
