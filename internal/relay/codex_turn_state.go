package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

const codexTurnStateHeader = "x-codex-turn-state"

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
}

func (s codexTurnStateScope) valid() bool {
	return s.userID > 0 &&
		s.apiKeyID > 0 &&
		strings.TrimSpace(s.sessionKey) != "" &&
		s.channelID > 0 &&
		s.channelKeyID > 0 &&
		s.credentialGeneration > 0
}

func (s codexTurnStateScope) key() string {
	return fmt.Sprintf("%d\x00%d\x00%s\x00%s\x00%d\x00%d\x00%d",
		s.userID, s.apiKeyID, s.sessionKey, s.turnID, s.channelID, s.channelKeyID, s.credentialGeneration)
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
	entry, ok := codexTurnStateStore.items[scope.key()]
	if !ok {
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
	if source == "" || !canTrustSessionSourceForUnknownResponsesCursor(source) {
		return false
	}
	if strings.Contains(source, "installation") {
		return false
	}
	return true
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
	}
	if !scope.valid() {
		return codexTurnStateScope{}, false
	}
	return scope, true
}

func rawCodexTurnStateScope(c *gin.Context, payload map[string]any, channel *dbmodel.Channel, channelKeyID int, channelKey string, metrics *rawProtocolRelayMetrics, clientSessionKey string) (codexTurnStateScope, bool) {
	if channel == nil || channel.ID <= 0 || channelKeyID <= 0 {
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
