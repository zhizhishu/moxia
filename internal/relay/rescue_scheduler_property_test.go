package relay

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/zhizhishu/moxia/internal/client"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// All oracle times are offsets from the first refusal. Nothing in the oracle calls
// nominalWait, jitteredWait, deadline(), next(), or reads scheduler counters.
const rescuePropertySeed int64 = 740429

func rescuePropertyNominal(round int) time.Duration {
	ms := [...]int{500, 1000, 2000, 4000, 8000}
	return time.Duration(ms[min(round-1, len(ms)-1)]) * time.Millisecond
}

// With zero jitter and no upstream floor, full nominal slots give the largest
// possible number of ordinary retries. There can be at most one tightened tail.
func rescuePropertyBound(window time.Duration) int {
	n := 0
	for spent := time.Duration(0); ; n++ {
		step := rescuePropertyNominal(n + 1)
		if spent+step >= window {
			if window-spent >= 500*time.Millisecond {
				return n + 1
			}
			return n
		}
		spent += step
	}
}

func rescuePropertyJitter(t *testing.T, read func() float64) {
	t.Helper()
	old := rescueJitterSource
	rescueJitterSource = read
	t.Cleanup(func() { rescueJitterSource = old })
}

func TestRescueSchedulerPropertyDecisionTraces(t *testing.T) {
	r := rand.New(rand.NewSource(rescuePropertySeed))
	origin := time.Unix(1_700_000_000, 0)
	sample := 0
	rescuePropertyJitter(t, func() float64 { return float64(sample) / 16 })
	for trial := 0; trial < 512; trial++ {
		window := time.Duration(1+r.Intn(55000)) * time.Millisecond
		total := time.Duration(1+r.Intn(65000)) * time.Millisecond
		d := min(window, total)
		s := newRescueScheduler(origin.Add(total))
		s.setWindow(window, true)
		s.begin(origin)
		at := time.Duration(0)
		bound := rescuePropertyBound(d)
		for round := 1; ; round++ {
			// Include recoverable errors, caller errors, delivered content and disconnects.
			status := []int{429, 429, 502, 503, 504}[r.Intn(5)]
			event := r.Intn(30)
			if event == 2 {
				status = http.StatusBadRequest
			}
			hint := time.Duration(r.Intn(10001)) * time.Millisecond
			switch r.Intn(8) {
			case 0, 1, 2:
				hint = 0
			case 3:
				hint = d - at // equality must not admit a dispatch
			case 4:
				hint = max(0, d-at-time.Duration(1+r.Intn(299))*time.Millisecond)
			}
			s.noteUpstreamRetryAfter(hint, origin.Add(at))
			s.noteUpstreamRetryAfter(hint/2, origin.Add(at)) // a shorter notice cannot erase it
			floor := at + hint
			// The rejection is received at at; selecting a group can take time.
			now := at + time.Duration(r.Intn(401))*time.Millisecond
			s.begin(origin.Add(now)) // re-entry cannot slide the origin
			if got := s.deadline(); !got.Equal(origin.Add(d)) {
				t.Fatalf("seed=%d trial=%d round=%d deadline=%v want=%v", rescuePropertySeed, trial, round, got, origin.Add(d))
			}
			sample = r.Intn(17)
			payload := `{"error":{"message":"fixture temporarily busy"}}`
			if status == http.StatusBadRequest {
				payload = `{"error":{"type":"invalid_request_error","message":"Failed to deserialize the JSON body"}}`
			}
			err := newUpstreamError(status, []byte(payload))
			got := s.next(rescueScheduleInput{
				Now:               origin.Add(now),
				Unrecoverable:     !isEligibleForInterventionRescue(err),
				BusinessCommitted: event == 0,
				ClientGone:        event == 1,
			})
			where := fmt.Sprintf("seed=%d trial=%d round=%d D=%s now=%s status=%d event=%d floor=%s jitter=%d/16",
				rescuePropertySeed, trial, round, d, now, status, event, floor, sample)
			nominal := rescuePropertyNominal(round)
			raw := now + nominal + nominal*time.Duration(sample)/80
			var stop rescueStopReason
			switch {
			case event == 0:
				stop = rescueStopCommitted
			case event == 1:
				stop = rescueStopClientGone
			case status == http.StatusBadRequest:
				stop = rescueStopUnrecoverable
			case now >= d:
				stop = rescueStopWindowExhausted
			case floor >= d:
				stop = rescueStopRetryAfterLate
			case raw >= d && d-now < 500*time.Millisecond:
				stop = rescueStopWindowExhausted
			}
			if stop != "" {
				if got.Dispatch || got.StopReason != stop {
					t.Fatalf("%s: got %+v want stop %v", where, got, stop)
				}
				break
			}
			if !got.Dispatch || round > bound {
				t.Fatalf("%s: got %+v want a schedulable retry within bound %d", where, got, bound)
			}
			target := now + got.Wait
			if target < floor || target >= d || got.Wait < 0 {
				t.Fatalf("%s: target %s violates upstream floor or absolute deadline", where, target)
			}
			if raw < d {
				if want := max(raw, floor); target != want || got.Wait < nominal {
					t.Fatalf("%s: ordinary target %s want %s (nominal %s)", where, target, want, nominal)
				}
			} else if want := max(d-200*time.Millisecond, floor); target != want || target < d-300*time.Millisecond {
				t.Fatalf("%s: final target %s want %s in [D-300ms,D)", where, target, want)
			}
			at = target // model timeline only; this is NOT a transport receipt
		}
	}
}

// Actual transport witnesses below exercise the authenticated handler, one synthetic
// credential and one direct member. Record only RoundTrip entries. No sockets, no sleeps
// in wall time, and no counting timers/iterator creation as upstream requests.
type rescuePropertyWireCase struct {
	name      string
	window    time.Duration
	total     time.Duration
	level     float64
	hints     []int // seconds at successive failed responses
	offsets   []time.Duration
	success   bool
	cancel    bool
	committed bool
}

func TestRescueSchedulerPropertyWireReceipts(t *testing.T) {
	ms := time.Millisecond
	sec := time.Second
	cases := []rescuePropertyWireCase{
		{
			name: "all-levels-and-tightened-tail", window: 27 * sec, total: 60 * sec,
			offsets: []time.Duration{0, 500 * ms, 1500 * ms, 3500 * ms, 7500 * ms, 15500 * ms, 23500 * ms, 26800 * ms},
		},
		{
			name: "total-clock-and-later-floor", window: 30 * sec, total: 2600 * ms, hints: []int{0, 0, 1},
			offsets: []time.Duration{0, 500 * ms, 1500 * ms, 2500 * ms}, success: true,
		},
		{
			name: "positive-jitter", window: 5 * sec, total: 20 * sec, level: 0.5,
			offsets: []time.Duration{0, 550 * ms, 1650 * ms}, success: true,
		},
		{
			name: "floor-exactly-at-D", window: sec, total: 20 * sec, hints: []int{1},
			offsets: []time.Duration{0},
		},
		{
			name: "cancel-during-backoff", window: 3 * sec, total: 20 * sec,
			offsets: []time.Duration{0}, cancel: true,
		},
		{
			name: "content-followed-by-read-failure", window: 3 * sec, total: 20 * sec,
			offsets: []time.Duration{0}, committed: true,
		},
	}
	for n, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, key, _, _ := tierRelayFixture(t)
			enableAutomaticRescue(t)
			withAutoRescueCap(t, tc.window)
			withRequestCeiling(t, tc.total)
			rescuePropertyJitter(t, func() float64 { return tc.level })
			proxy := fmt.Sprintf("http://127.0.0.1:%d", 16240+n)
			cl, err := client.GetHTTPClientCustomProxy(proxy)
			if err != nil {
				t.Fatal(err)
			}
			old := cl.Transport
			t.Cleanup(func() { cl.Transport = old })
			ch := createPathTestChannel(t, ctx, "rescue-property", outbound.OutboundTypeOpenAIChat, "http://127.0.0.1:1", tierRequestModel, func(ch *dbmodel.Channel) {
				ch.CircuitMode = dbmodel.CircuitModeDirect
				ch.Proxy, ch.ChannelProxy = true, &proxy
			})
			balancer.ResetChannel(ch.ID)
			withAccessRouteToChannels(t, ctx, tierRequestModel, tierRequestModel, ch)
			router := tierChatRouter()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var mu sync.Mutex
				var receipts []time.Time
				rng := rand.New(rand.NewSource(rescuePropertySeed + int64(n)))
				cl.Transport = replayTestTransport(func(req *http.Request) (*http.Response, error) {
					mu.Lock()
					defer mu.Unlock()
					i := len(receipts)
					receipts = append(receipts, time.Now())
					if i >= len(tc.offsets) {
						cancel() // stop a broken loop; this unexpected send stays on the ledger
						return nil, fmt.Errorf("unexpected extra fixture dispatch %d", i)
					}
					if tc.cancel && i == 0 {
						time.AfterFunc(125*ms, cancel)
					}
					rec := httptest.NewRecorder()
					if tc.committed {
						rec.Header().Set("Content-Type", "text/event-stream")
						rec.WriteHeader(http.StatusOK)
						resp := rec.Result()
						resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(chatContentEvent("PROPERTY-COMMITTED")), iotest.ErrReader(io.ErrUnexpectedEOF)))
						resp.ContentLength = -1
						return resp, nil
					}
					if tc.success && i == len(tc.offsets)-1 {
						writeReservationChatSuccess(rec)
					} else {
						if i < len(tc.hints) && tc.hints[i] > 0 {
							rec.Header().Set("Retry-After", strconv.Itoa(tc.hints[i]))
						}
						rec.Header().Set("Content-Type", "application/json")
						rec.WriteHeader([]int{429, 502, 503}[rng.Intn(3)])
						_, _ = rec.WriteString(`{"error":{"message":"fixture temporarily busy","type":"server_error"}}`)
					}
					return rec.Result(), nil
				})
				body := tierChatBody
				if tc.committed {
					body = strings.Replace(body, `{"model":`, `{"stream":true,"model":`, 1)
				}
				req := httptest.NewRequest(http.MethodPost, tierChatPath, strings.NewReader(body)).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+key.APIKey)
				rec := httptest.NewRecorder()
				start := time.Now()
				router.ServeHTTP(rec, req)
				if tc.cancel && ctx.Err() != context.Canceled {
					t.Fatal("missing cancellation witness inside live request")
				}
				if tc.committed && !strings.Contains(rec.Body.String(), "PROPERTY-COMMITTED") {
					t.Fatalf("first business content did not reach client: %s", rec.Body.String())
				}
				if tc.success && (rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"content":"ok"`)) {
					t.Fatalf("missing recovered business response: status=%d body=%s", rec.Code, rec.Body.String())
				}
				if !tc.success && !tc.cancel && !tc.committed && rec.Code == http.StatusOK {
					t.Fatalf("failed witness ended in empty success: %s", rec.Body.String())
				}
				// Catch any late/disconnected resend too, not only hits before ServeHTTP returned.
				time.Sleep(min(tc.window, tc.total) + sec)
				mu.Lock()
				defer mu.Unlock()
				if len(receipts) != len(tc.offsets) || len(receipts)-1 > rescuePropertyBound(min(tc.window, tc.total)) {
					t.Fatalf("actual transport receipts=%v, want offsets=%v", receipts, tc.offsets)
				}
				for i, ts := range receipts {
					if off := ts.Sub(start); off != tc.offsets[i] || off >= min(tc.window, tc.total) {
						t.Fatalf("receipt %d offset=%s want=%s within D=%s", i, off, tc.offsets[i], min(tc.window, tc.total))
					}
				}
			})
		})
	}
}
