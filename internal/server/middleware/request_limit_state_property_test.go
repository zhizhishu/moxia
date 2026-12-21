package middleware

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
)

// Compare a burst of independent clients against a finite-capacity bucket;
// every acquisition finishes before any release. No scheduling order is assumed.
func TestRequestLimitStateBucketModel(t *testing.T) {
	setupMiddlewareAuthDB(t)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxConcurrent: 5})
	l := newRequestLimitConcurrencyLimiter()
	var won, denied, unlimited, stale int
	for _, user := range []bool{false, true} {
		for _, planCap := range []int{0, 3} {
			for _, userCap := range []int{0, 2} {
				owner := model.User{RequestLimitEnabled: user, RequestLimitMaxConcurrent: userCap}
				plan := &model.AccessPlan{ID: 19, RequestLimitMaxConcurrent: planCap}
				layer, planID, on := resolveRequestLimit(nil, owner, plan, nil)
				want := 5
				if planCap > 0 {
					want = 3
				}
				if user {
					want = userCap
				}
				if !on || planID != plan.ID || layer.maxConcurrent != want {
					t.Fatalf("user=%t/%d plan=%d: layer=%+v planID=%d on=%t", user, userCap, planCap, layer, planID, on)
				}
				key := requestLimitCounterKey{userID: 11, planID: planID}
				start := make(chan struct{})
				var group sync.WaitGroup
				var slots [9]*requestLimitConcurrencySlot
				var allowed [9]bool
				for i := range slots {
					group.Add(1)
					go func() {
						defer group.Done()
						<-start
						d, slot := l.acquire(key, layer.maxConcurrent)
						allowed[i], slots[i] = d.allowed, slot
					}()
				}
				close(start)
				group.Wait()
				n := 0
				for i, slot := range slots {
					if allowed[i] {
						n++
					} else {
						denied++
					}
					if (slot != nil) != (allowed[i] && want != 0) {
						t.Fatalf("admission/handle mismatch: cap=%d actor=%d", want, i)
					}
				}
				if want == 0 {
					unlimited++
					if n != len(slots) {
						t.Fatal("unlimited bucket refused a client")
					}
				} else if n != want {
					t.Fatalf("won %d of capacity %d", n, want)
				}
				won += n
				if got := l.inFlightOf(key); got != want {
					t.Fatalf("occupied=%d want=%d", got, want)
				}
				for _, other := range []requestLimitCounterKey{{userID: 12, planID: planID}, {userID: 11, planID: planID + 1}} {
					d, independent := l.acquire(other, 1)
					if !d.allowed || independent == nil {
						t.Fatal("different bucket refused")
					}
					independent.release()
				}
				l.reset()
				_, replacement := l.acquire(key, 1)
				for _, slot := range slots {
					slot.release()
					slot.release()
				}
				if l.inFlightOf(key) != 1 {
					t.Fatal("old generation returned a replacement slot")
				}
				stale += want
				replacement.release()
				if len(l.inFlight) != 0 {
					t.Fatal("bucket not drained")
				}
			}
		}
	}
	if won == 0 || denied == 0 || unlimited == 0 || stale == 0 {
		t.Fatal("missing bucket witnesses", won, denied, unlimited, stale)
	}
}

func TestRequestLimitStateTerminalAndRollback(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	user := createMiddlewareAuthUser(t, ctx)
	key := seedRequestLimitSlot(t, ctx, user, "synthetic-state", "sk-moxia-synthetic-state",
		model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1, MaxSuccess: 1, MaxConcurrent: 1})
	for _, event := range []string{"ok", "cancel", "panic"} {
		ResetRequestLimits()
		reqCtx, cancel := context.WithCancel(ctx)
		var plan requestLimitSlotPlanID
		calls := 0
		router := newRequestLimitSlotRouter(&plan, func(c *gin.Context) {
			calls++
			if requestLimitConcurrency.inFlightOf(requestLimitCounterKey{userID: user.ID, planID: plan.load()}) != 1 {
				t.Fatal("missing admitted concurrency witness")
			}
			switch event {
			case "cancel":
				cancel()
			case "panic":
				panic("synthetic terminal")
			default:
				c.Status(http.StatusOK)
			}
		})
		func() {
			defer func() {
				p := recover()
				if event == "panic" && p != "synthetic terminal" || event != "panic" && p != nil {
					t.Fatalf("event=%s unexpected panic: %v", event, p)
				}
			}()
			doRequestLimitSlotRequestWithContext(router, reqCtx, key.APIKey)
		}()
		cancel()
		bucket := requestLimitCounterKey{userID: user.ID, planID: plan.load()}
		n, in, ok := requestLimitSuccessBucket(user.ID, plan.load())
		if !ok || in != 0 || (event == "ok" && n != 1) || (event != "ok" && n != 0) || requestLimitConcurrency.inFlightOf(bucket) != 0 {
			t.Fatalf("terminal=%s success=%d reserved=%d bucket=%t", event, n, in, ok)
		}
		// The request-count gate is full. Its rejection must undo the earlier concurrency reservation.
		if rec := doRequestLimitSlotRequest(router, key.APIKey); rec.Code != 429 || calls != 1 || requestLimitConcurrency.inFlightOf(bucket) != 0 {
			t.Fatalf("event=%s rejected=%d calls=%d occupied=%d", event, rec.Code, calls, requestLimitConcurrency.inFlightOf(bucket))
		}
	}
}
