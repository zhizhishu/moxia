package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

type authPolicyFixture struct {
	*authLimitStore
	at time.Time
}

func newAuthPolicyFixture() *authPolicyFixture {
	f := &authPolicyFixture{at: time.Unix(60, 0)}
	f.authLimitStore = &authLimitStore{entries: make(map[string]*authLimitBucket), now: func() time.Time { return f.at }}
	return f
}

func (f *authPolicyFixture) expect(t *testing.T, rules []authLimitRule, failures bool, retry int) {
	t.Helper()
	got, allowed := f.allow(rules, failures)
	if got != retry || allowed != (retry == 0) {
		t.Fatalf("allow = (%d, %t), expected (%d, %t)", got, allowed, retry, retry == 0)
	}
}

func TestAuthPolicyLoginPairWindowAndUnlock(t *testing.T) {
	f := newAuthPolicyFixture()
	one := loginLimitRules("peer-a", "  Example  ")
	same := loginLimitRules("peer-a", "EXAMPLE")
	for range 40 {
		f.expect(t, same, true, 0) // Checking without a failure consumes nothing.
	}
	if len(f.entries) != 0 {
		t.Fatal("empty checks created entries")
	}
	for range 9 {
		f.failure(one)
	}
	f.at = f.at.Add(5 * time.Minute)
	f.failure(same) // All nine initial observations expired at the exact edge.
	f.expect(t, one, true, 0)
	for range 9 {
		f.failure(one)
	}
	f.expect(t, same, true, 900)
	f.expect(t, loginLimitRules("peer-b", "example"), true, 0)
	f.expect(t, loginLimitRules("peer-a", "other"), true, 0)
	f.at = f.at.Add(15*time.Minute - time.Millisecond)
	f.expect(t, one, true, 1)
	f.at = f.at.Add(time.Millisecond)
	f.expect(t, one, true, 0)
}

func TestAuthPolicyLoginSuccessClearsPairButNotPeerHistory(t *testing.T) {
	f := newAuthPolicyFixture()
	for i := range 3 {
		r := loginLimitRules("peer-a", strconv.Itoa(i))
		for range 10 {
			f.failure(r)
		}
		f.expect(t, r, true, 900)
		f.forget(r[0].key)
		if i != 2 {
			f.expect(t, r, true, 0)
		}
	}
	f.expect(t, loginLimitRules("peer-a", "unseen"), true, 900)
	f.expect(t, loginLimitRules("peer-b", "unseen"), true, 0)
	// An in-flight failure must not extend an existing peer lock.
	f.at = f.at.Add(5 * time.Minute)
	f.failure(loginLimitRules("peer-a", "pending"))
	f.expect(t, loginLimitRules("peer-a", "unseen"), true, 600)
}

func TestAuthPolicyRegistrationSlidingBoundary(t *testing.T) {
	f := newAuthPolicyFixture()
	r := registerLimitRules("peer-a")
	f.expect(t, r, false, 0)
	f.at = f.at.Add(time.Minute)
	for range 19 {
		f.expect(t, r, false, 0)
	}
	f.expect(t, r, false, 540)
	f.expect(t, registerLimitRules("peer-b"), false, 0)
	f.at = f.at.Add(9*time.Minute - time.Millisecond)
	f.expect(t, r, false, 1)
	f.at = f.at.Add(time.Millisecond)
	f.expect(t, r, false, 0)
	f.expect(t, r, false, 60)
}

func TestAuthPolicySensitiveDimensionsAreAtomic(t *testing.T) {
	f := newAuthPolicyFixture()
	r := sensitiveLimitRules("redeem", "peer-a", 1)
	for range 15 {
		f.expect(t, r, false, 0)
	}
	f.expect(t, sensitiveLimitRules("redeem", "peer-b", 1), false, 300)
	for range 10 {
		f.expect(t, r, false, 300)
	}
	second := sensitiveLimitRules("redeem", "peer-a", 2)
	for range 15 {
		f.expect(t, second, false, 0)
	}
	f.expect(t, sensitiveLimitRules("redeem", "peer-a", 3), false, 300)
	f.expect(t, sensitiveLimitRules("change_password", "peer-a", 1), false, 0)
	f.expect(t, sensitiveLimitRules("redeem", "peer-b", 3), false, 0)
	f.at = f.at.Add(5 * time.Minute)
	f.expect(t, r, false, 0)
}

func TestAuthPolicyConcurrentRegisterAdmissions(t *testing.T) {
	f := newAuthPolicyFixture()
	r := registerLimitRules("fixture")
	var wg sync.WaitGroup
	results := make(chan bool, 64)
	for range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, allowed := f.allow(r, false)
			results <- allowed
		}()
	}
	wg.Wait()
	close(results)
	admitted := 0
	for ok := range results {
		if ok {
			admitted++
		}
	}
	if admitted != 20 {
		t.Fatalf("admitted %d concurrent decisions, want 20", admitted)
	}
}

func TestAuthPolicyCapacityReclaimsExpiredBeforeOldest(t *testing.T) {
	f := newAuthPolicyFixture()
	older := registerLimitRules("older")
	f.expect(t, older, false, 0)
	f.at = f.at.Add(time.Minute)
	for i := range authMaxEntries - 1 {
		short := []authLimitRule{{"short:" + strconv.Itoa(i), 2, authWindow}}
		f.expect(t, short, false, 0)
	}
	f.at = f.at.Add(5 * time.Minute)
	f.expect(t, registerLimitRules("fresh"), false, 0)
	if len(f.entries) != 2 || f.entries[older[0].key] == nil {
		t.Fatal("expired shorter windows should be reclaimed before the older live one")
	}
	for i := range authMaxEntries - 2 {
		f.expect(t, registerLimitRules(strconv.Itoa(i)), false, 0)
	}
	f.expect(t, registerLimitRules("one-more"), false, 0)
	if len(f.entries) != authMaxEntries || f.entries[older[0].key] != nil {
		t.Fatal("expected oldest remaining entry eviction at capacity")
	}
}

func TestAuthPolicyResetAnd429Envelope(t *testing.T) {
	ResetAuthLimitersForTest()
	t.Cleanup(ResetAuthLimitersForTest)
	r := registerLimitRules("fixture")
	for range 20 {
		authLimits.allow(r, false)
	}
	if _, ok := authLimits.allow(r, false); ok {
		t.Fatal("expected full window")
	}
	ResetAuthLimitersForTest()
	if _, ok := authLimits.allow(r, false); !ok {
		t.Fatal("reset did not restore capacity")
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	RespondRateLimited(c, 0, "slow down")
	var body struct {
		Code      int    `json:"code"`
		ErrorCode string `json:"error_code"`
		Message   string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" ||
		body.Code != w.Code || body.ErrorCode != "rate_limited" || body.Message != "slow down" {
		t.Fatalf("unexpected rate limit envelope: %d, %v, %+v", w.Code, w.Header(), body)
	}
}
