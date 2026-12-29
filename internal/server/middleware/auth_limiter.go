package middleware

import (
	"container/list"
	"crypto/sha256"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

const (
	authMaxEntries = 4096
	authWindow     = 5 * time.Minute
	registerWindow = 10 * time.Minute
	loginLock      = 15 * time.Minute
)

type authLimitRule struct {
	key    string
	limit  int
	window time.Duration
}

type authLimitBucket struct {
	key     string
	hits    []time.Time
	locked  time.Time
	updated time.Time
	ttl     time.Duration
	link    *list.Element
}

type authLimitStore struct {
	mu      sync.Mutex
	entries map[string]*authLimitBucket
	// Within each fixed TTL, update order is also expiry order.
	queues [3]list.List
	now    func() time.Time
}

var authLimits = authLimitStore{entries: make(map[string]*authLimitBucket), now: time.Now}

func (s *authLimitStore) queue(ttl time.Duration) *list.List {
	switch ttl {
	case registerWindow:
		return &s.queues[1]
	case loginLock:
		return &s.queues[2]
	default:
		return &s.queues[0]
	}
}

func (s *authLimitStore) remove(b *authLimitBucket) {
	s.queue(b.ttl).Remove(b.link)
	delete(s.entries, b.key)
}

// Keep the other dimension of this same decision resident while making room.
func (s *authLimitStore) makeRoom(now time.Time, keep []authLimitRule) {
	if len(s.entries) < authMaxEntries {
		return
	}
	var oldest *authLimitBucket
	for i := range s.queues {
		for e := s.queues[i].Front(); e != nil; {
			b := e.Value.(*authLimitBucket)
			e = e.Next()
			if !now.Before(b.updated.Add(b.ttl)) {
				s.remove(b)
				continue
			}
			if b.key == keep[0].key || (len(keep) == 2 && b.key == keep[1].key) {
				continue
			}
			if oldest == nil || b.updated.Before(oldest.updated) {
				oldest = b
			}
			break
		}
	}
	if len(s.entries) >= authMaxEntries {
		s.remove(oldest)
	}
}

func (s *authLimitStore) retry(r authLimitRule, now time.Time, failures bool) time.Duration {
	b := s.entries[r.key]
	if b == nil {
		return 0
	}
	if now.Before(b.locked) {
		return b.locked.Sub(now)
	}
	for len(b.hits) != 0 && !now.Before(b.hits[0].Add(r.window)) {
		b.hits = b.hits[1:]
	}
	if !failures && len(b.hits) >= r.limit {
		return b.hits[0].Add(r.window).Sub(now)
	}
	return 0
}

func (s *authLimitStore) record(r authLimitRule, now time.Time, failures bool, keep []authLimitRule) {
	b := s.entries[r.key]
	if b == nil {
		s.makeRoom(now, keep)
		b = &authLimitBucket{key: r.key}
		s.entries[r.key] = b
	} else {
		s.queue(b.ttl).Remove(b.link)
	}
	b.updated, b.ttl = now, r.window
	b.hits = append(b.hits, now)
	if failures && len(b.hits) >= r.limit {
		b.hits, b.ttl, b.locked = nil, loginLock, now.Add(loginLock)
	}
	b.link = s.queue(b.ttl).PushBack(b)
}

// Check both dimensions together. A denied sensitive request spends neither
// budget. Login checks never spend budget; only verified failures are recorded.
func (s *authLimitStore) allow(rules []authLimitRule, failures bool) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var wait time.Duration
	for _, r := range rules {
		wait = max(wait, s.retry(r, now, failures))
	}
	if wait > 0 {
		return int((wait + time.Second - 1) / time.Second), false
	}
	if !failures {
		for _, r := range rules {
			s.record(r, now, false, rules)
		}
	}
	return 0, true
}

func (s *authLimitStore) failure(rules []authLimitRule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, r := range rules {
		if s.retry(r, now, true) == 0 {
			s.record(r, now, true, rules)
		}
	}
}

func (s *authLimitStore) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.entries[key]; b != nil {
		s.remove(b)
	}
}

func authLimitIP(c *gin.Context) string {
	ip, err := netip.ParseAddr(ResolveClientIP(c))
	if err != nil {
		return "unknown"
	}
	return ip.Unmap().String()
}

func loginLimitRules(ip, username string) []authLimitRule {
	// Bound the retained key size even for an oversized username.
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(username))))
	return []authLimitRule{
		{"login:user:" + ip + "|" + string(sum[:]), 10, authWindow},
		{"login:ip:" + ip, 30, authWindow},
	}
}

func CheckLoginAllowed(c *gin.Context, username string) (retryAfterSec int, allowed bool) {
	return authLimits.allow(loginLimitRules(authLimitIP(c), username), true)
}

func RecordLoginFailure(c *gin.Context, username string) {
	authLimits.failure(loginLimitRules(authLimitIP(c), username))
}

func RecordLoginSuccess(c *gin.Context, username string) {
	authLimits.forget(loginLimitRules(authLimitIP(c), username)[0].key)
}

func registerLimitRules(ip string) []authLimitRule {
	return []authLimitRule{{"register:ip:" + ip, 20, registerWindow}}
}

func AllowRegisterAttempt(c *gin.Context) (retryAfterSec int, allowed bool) {
	return authLimits.allow(registerLimitRules(authLimitIP(c)), false)
}

func sensitiveLimitRules(action, ip string, userID int) []authLimitRule {
	return []authLimitRule{
		{action + ":user:" + strconv.Itoa(userID), 15, authWindow},
		{action + ":ip:" + ip, 30, authWindow},
	}
}

func AllowSensitiveUserAction(c *gin.Context, action string, userID int) (retryAfterSec int, allowed bool) {
	switch action {
	case "change_password", "redeem", "assistant_rule":
		return authLimits.allow(sensitiveLimitRules(action, authLimitIP(c), userID), false)
	default:
		return 1, false
	}
}

func RespondRateLimited(c *gin.Context, retryAfterSec int, message string) {
	c.Header("Retry-After", strconv.Itoa(max(1, retryAfterSec)))
	resp.ErrorWithCode(c, http.StatusTooManyRequests, "rate_limited", message)
}

func ResetAuthLimitersForTest() {
	authLimits.mu.Lock()
	defer authLimits.mu.Unlock()
	clear(authLimits.entries)
	for i := range authLimits.queues {
		authLimits.queues[i].Init()
	}
}
