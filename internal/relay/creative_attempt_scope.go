package relay

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
)

// Only in-memory identifiers travel to the worker. Nothing here comes from a
// public request header; neither keys, URLs nor response bodies leave relay.
type CreativeRoute struct {
	KeyID    int
	identity [32]byte
}
type CreativeFacts struct {
	Route  CreativeRoute
	Sent   bool
	Reason string
	Floor  time.Duration
	Denied bool
}
type CreativeAttempt struct {
	mu         sync.Mutex
	expected   CreativeRoute
	permit     func(context.Context) (bool, error)
	spent      bool
	dialFailed bool
	facts      CreativeFacts
}
type creativeContextKey struct{}

func NewCreativeAttempt(ctx context.Context, pinned CreativeRoute, permit func(context.Context) (bool, error)) (context.Context, *CreativeAttempt) {
	a := &CreativeAttempt{expected: pinned, permit: permit}
	return context.WithValue(ctx, creativeContextKey{}, a), a
}
func creativeScope(c *gin.Context) *CreativeAttempt {
	if c == nil || c.Request == nil {
		return nil
	}
	if v, ok := c.Get("creative_worker_attempt"); ok {
		a, _ := v.(*CreativeAttempt)
		return a
	}
	a, _ := c.Request.Context().Value(creativeContextKey{}).(*CreativeAttempt)
	return a
}
func BindCreativeAttempt(c *gin.Context) {
	if a := creativeScope(c); a != nil {
		c.Set("creative_worker_attempt", a)
	}
}

func (a *CreativeAttempt) ChannelView(ch dbmodel.Channel, model string) (dbmodel.Channel, error) {
	// Filter the saved channel's keys BEFORE invoking internal relay so its
	// iterator can see at most one key (no multi-key fan-out or race multiplication).
	// Disabled channels, cloak/uTLS profiles and direct circuit mode remain allowed,
	// matching Moxia's documented channel-test/creative behavior.
	keys := a.selectKey(&ch, model, ch.Keys)
	if len(keys) != 1 {
		return dbmodel.Channel{}, errCreativeNotAdmitted
	}
	ch.Keys = []dbmodel.ChannelKey{keys[0]}
	ch.RaceMode = false
	ch.QueueSize = 0 // never wait inside relay; the durable queue schedules local contention
	return ch, nil
}

func (a *CreativeAttempt) Facts() CreativeFacts { a.mu.Lock(); defer a.mu.Unlock(); return a.facts }

var errCreativeNotAdmitted = errors.New("creative attempt not admitted")

func (a *CreativeAttempt) selectKey(ch *dbmodel.Channel, model string, keys []dbmodel.ChannelKey) []dbmodel.ChannelKey {
	if ch.ID <= 0 {
		return nil
	}
	direct := ch.ResolveCircuitMode() == dbmodel.CircuitModeDirect
	if !direct && balancer.SnapshotKeyRuntime(ch.ID, 0, model).CooldownRemainingMs > 0 {
		return nil
	}
	for i, k := range keys {
		if !k.Enabled || k.ChannelKey == "" || k.ID <= 0 || (a.expected.KeyID != 0 && a.expected.KeyID != k.ID) {
			continue
		}
		if !direct {
			var wait time.Duration
			switch k.StatusCode {
			case 401:
				wait = dbmodel.ChannelKeyAuthErrorCooldown
			case 429:
				wait = dbmodel.ChannelKeyCooldown
			case 502, 503, 504, 520, 529:
				wait = dbmodel.ChannelKeyTransientCooldown
			case 402, 403:
				continue
			}
			if wait > 0 && time.Now().Before(time.Unix(k.LastUseTimeStamp, 0).Add(wait)) {
				continue
			}
			if ch.ResolveCircuitMode() == dbmodel.CircuitModeStandard {
				if trip, _ := balancer.IsTripped(ch.ID, k.ID, model); trip {
					continue
				}
			}
			if balancer.SnapshotKeyRuntime(ch.ID, k.ID, model).CooldownRemainingMs > 0 {
				continue
			}
		}
		return keys[i : i+1]
	}
	return nil
}

// Reserve once at the physical send boundary (not before the shared RPM/TPM
// gate). Compatibility fallbacks inside forward() also pass this fence.
func (a *CreativeAttempt) admit(ra *relayAttempt, req *http.Request, cl *http.Client) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.spent || a.permit == nil || req == nil || req.URL == nil || req.Method != http.MethodPost || req.Body == nil || req.Body == http.NoBody || req.ContentLength == 0 || req.Context().Err() != nil || !knownCreativeClient(cl) {
		return errCreativeNotAdmitted
	}
	if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
		return errCreativeNotAdmitted
	}
	for h := range req.Header {
		if strings.EqualFold(h, "Idempotency-Key") || strings.EqualFold(h, "X-Idempotency-Key") {
			return errCreativeNotAdmitted
		}
	}
	if len(a.selectKey(ra.channel, ra.resolveRuntimeModel(), []dbmodel.ChannelKey{ra.usedKey})) != 1 {
		return errCreativeNotAdmitted
	}
	route := creativeRouteIdentity(ra, req)
	if a.expected.KeyID != 0 && route != a.expected {
		return errCreativeNotAdmitted
	}
	a.spent = true
	ok, err := a.permit(req.Context())
	if err != nil || !ok {
		a.facts.Denied = true
		return errCreativeNotAdmitted
	}
	a.facts.Route = route
	a.facts.Sent = true
	return nil
}

// Single-submit safety is enforced by a.do() (GetBody=nil, Close=true, no redirect
// following) so standard, proxy, and cloaked uTLS channel transports all work safely.
func knownCreativeClient(cl *http.Client) bool {
	return cl != nil
}

func creativeRouteIdentity(ra *relayAttempt, req *http.Request) CreativeRoute {
	// Length-delimited, deterministic encoding. Replacing a credential, endpoint,
	// proxy configuration, model, parameter override or custom header invalidates the pin.
	raw, _ := json.Marshal([]any{ra.channel.ID, ra.channel.Type, ra.usedKey.ChannelKey, ra.resolveRuntimeModel(), req.URL.String(), req.Host, ra.channel.Proxy, ra.channel.ChannelProxy, ra.channel.ParamOverride, ra.channel.CustomHeader, ra.channel.Cloak, ra.channel.SystemPromptOverride, ra.channel.PromptOverrideEnabled})
	return CreativeRoute{ra.usedKey.ID, sha256.Sum256(raw)}
}
func (a *CreativeAttempt) do(cl *http.Client, req *http.Request) (*http.Response, error) {
	var gotConn bool
	var traceMu sync.Mutex
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { traceMu.Lock(); gotConn = true; traceMu.Unlock() }}
	r := req.Clone(httptrace.WithClientTrace(req.Context(), trace))
	// Non-rewindable POST with no idempotency headers: a transport must not
	// replay a submitted body. Never issue a second POST following a redirect.
	r.GetBody = nil
	r.Close = true
	one := &http.Client{Transport: cl.Transport, Timeout: cl.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := one.Do(r)
	var ne *net.OpError
	traceMu.Lock()
	preConnect := !gotConn
	traceMu.Unlock()
	if preConnect && resp == nil && errors.As(err, &ne) && ne.Op == "dial" && (ne.Timeout() || errors.Is(ne.Err, syscall.ECONNREFUSED) || errors.Is(ne.Err, syscall.ECONNRESET)) {
		a.mu.Lock()
		a.dialFailed = true
		a.mu.Unlock()
	}
	return resp, err
}
func (a *CreativeAttempt) observe(d errorjudge.Decision, err error, committed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.facts.Sent || committed || !d.ShouldRetry() {
		return
	}
	if a.dialFailed && d.Category == errorjudge.CategoryUpstreamError {
		a.facts.Reason = "network_error"
		a.facts.Floor = d.Cooldown
		return
	}
	up := upstreamErrorOf(err)
	if up == nil {
		return
	}
	status := up.StatusCode()
	if status == http.StatusBadGateway || status == http.StatusServiceUnavailable {
		var body map[string]json.RawMessage
		if json.Unmarshal([]byte(up.Body()), &body) == nil && body["usage"] != nil {
			return
		}
		a.facts.Reason = "upstream_transient"
		a.facts.Floor = max(d.Cooldown, upstreamRetryAfter(err))
		return
	}
	if status != http.StatusTooManyRequests || d.Category != errorjudge.CategoryRateLimited || d.RuleID != "upstream.rate_limited" {
		return
	}
	// Require a structured rate refusal, not a bare status, unknown gateway
	// response, hard quota, or an envelope carrying partial results or usage.
	var body map[string]json.RawMessage
	if json.Unmarshal([]byte(up.Body()), &body) != nil || len(body) != 1 || body["error"] == nil {
		return
	}
	code, typ := upstreamErrorFields([]byte(up.Body()))
	if code != "rate_limit_exceeded" && code != "rate_limit_error" && !(code == "" && typ == "rate_limit_error") {
		return
	}
	a.facts.Reason = "rate_limited"
	a.facts.Floor = max(d.Cooldown, upstreamRetryAfter(err))
}
