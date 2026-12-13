package op

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

var relayLogSubscribers = make(map[chan model.RelayLog]struct{})

var relayLogSubscribersLock sync.RWMutex

type relayLogStreamTokenScope struct {
	UserID        int
	APIKeyID      int
	Endpoint      string
	RequestSource string
	Provider      string
	Model         string
	Severity      string
	Search        string
	RetriedOnly   bool
	HideModelTest bool
	// UpstreamModelMismatch 三态筛选: nil=不筛, true/false=只要上游回显不一致/一致的行。
	UpstreamModelMismatch *bool
	IsAdmin               bool
	StartTime             int
	EndTime               int
	HasTimeRange          bool
	createdAt             time.Time
}

var relayLogStreamTokens = make(map[string]relayLogStreamTokenScope)

var relayLogStreamTokensLock sync.RWMutex

func RelayLogStreamTokenCreate(scope model.RelayLogScope, isAdmin bool) (string, error) {
	return RelayLogStreamTokenCreateWithTimeRange(scope, isAdmin, nil, nil)
}

func RelayLogStreamTokenCreateWithTimeRange(scope model.RelayLogScope, isAdmin bool, startTime, endTime *int) (string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	token := hex.EncodeToString(bytes)
	tokenScope := relayLogStreamTokenScope{
		UserID:        scope.UserID,
		APIKeyID:      scope.APIKeyID,
		Endpoint:      scope.Endpoint,
		RequestSource: scope.RequestSource,
		Provider:      scope.Provider,
		Model:         scope.Model,
		Severity:      scope.Severity,
		Search:        scope.Search,
		RetriedOnly:   scope.RetriedOnly,
		HideModelTest: scope.HideModelTest,

		UpstreamModelMismatch: scope.UpstreamModelMismatch,
		IsAdmin:               isAdmin,
		createdAt:             time.Now(),
	}
	if startTime != nil && endTime != nil {
		tokenScope.StartTime = *startTime
		tokenScope.EndTime = *endTime
		tokenScope.HasTimeRange = true
	}

	relayLogStreamTokensLock.Lock()
	relayLogStreamTokens[token] = tokenScope
	relayLogStreamTokensLock.Unlock()

	return token, nil
}

func RelayLogStreamTokenVerify(token string) (relayLogStreamTokenScope, bool) {
	relayLogStreamTokensLock.RLock()
	scope, ok := relayLogStreamTokens[token]
	relayLogStreamTokensLock.RUnlock()
	return scope, ok
}

func RelayLogStreamTokenRevoke(token string) {
	relayLogStreamTokensLock.Lock()
	delete(relayLogStreamTokens, token)
	relayLogStreamTokensLock.Unlock()
}

// RelayLogStreamTokenSweep drops stream tokens minted more than olderThan ago and returns
// how many were removed. Tokens are single-use (revoked on consume), but one created and
// never consumed — the admin opened the log page then closed it before the SSE connected —
// otherwise lingers forever. A minted token is meant to be redeemed within seconds, so a
// generous sweep age reclaims only genuinely-dead tokens.
func RelayLogStreamTokenSweep(olderThan time.Duration) int {
	if olderThan <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-olderThan)
	relayLogStreamTokensLock.Lock()
	removed := 0
	for token, scope := range relayLogStreamTokens {
		if scope.createdAt.Before(cutoff) {
			delete(relayLogStreamTokens, token)
			removed++
		}
	}
	relayLogStreamTokensLock.Unlock()
	return removed
}

func RelayLogSubscribe() chan model.RelayLog {
	ch := make(chan model.RelayLog, 10)
	relayLogSubscribersLock.Lock()
	relayLogSubscribers[ch] = struct{}{}
	relayLogSubscribersLock.Unlock()
	return ch
}

func RelayLogUnsubscribe(ch chan model.RelayLog) {
	relayLogSubscribersLock.Lock()
	delete(relayLogSubscribers, ch)
	relayLogSubscribersLock.Unlock()
	close(ch)
}

func notifySubscribers(relayLog model.RelayLog) {
	relayLogSubscribersLock.RLock()
	defer relayLogSubscribersLock.RUnlock()

	for ch := range relayLogSubscribers {
		select {
		case ch <- relayLog:
		default:
		}
	}
}
