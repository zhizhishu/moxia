package balancer

import (
	"context"
	"math/rand/v2"
	"sync"
	"testing"
	"time"
)

func TestChannelGateStateModel(t *testing.T) {
	type handle struct {
		a                *GateAdmission
		tokens           int64
		sealed, released bool
	}
	var rejected, refunded, retained, unlimited int
	for seed := range 1024 {
		r := rand.New(rand.NewPCG(6, uint64(seed)))
		g := &channelGate{}
		now := time.Unix(12345, 0)
		var hs []handle
		var flight, rpm, tpm int64
		for step := range 36 {
			if len(hs) == 0 || r.IntN(3) == 0 {
				cap := r.IntN(4)
				tokens := int64(1 + r.IntN(8))
				a, why := g.tryAcquire(cap, 0, 0, tokens, now)
				want := cap == 0 || flight < int64(cap)
				if (a != nil) != want || (!want && why != ChannelGateReasonConcurrency) {
					t.Fatalf("seed=%d step=%d cap=%d flight=%d reason=%s", seed, step, cap, flight, why)
				}
				if want {
					if cap == 0 {
						unlimited++
					}
					flight++
					rpm++
					tpm += tokens
					hs = append(hs, handle{a: a, tokens: tokens})
				} else {
					rejected++
				}
			} else {
				h := &hs[r.IntN(len(hs))]
				if r.IntN(2) == 0 {
					h.a.Seal()
					h.sealed = true
				} else {
					h.a.Release()
					h.a.Release()
					if !h.released {
						h.released = true
						flight--
						if h.sealed {
							retained++
						} else {
							refunded++
							rpm--
							tpm -= h.tokens
						}
					}
				}
			}
			var gotTPM int64
			for _, mark := range g.tpmWindow {
				gotTPM += mark.tokens
			}
			if g.inFlight != flight || int64(len(g.rpmWindow)) != rpm || gotTPM != tpm {
				t.Fatalf("seed=%d step=%d want flight/rpm/tpm %d/%d/%d got %d/%d/%d", seed, step, flight, rpm, tpm, g.inFlight, len(g.rpmWindow), gotTPM)
			}
		}
		for _, h := range hs {
			h.a.Release()
		}
		if g.inFlight != 0 {
			t.Fatalf("seed=%d leaked handles", seed)
		}
	}
	if rejected == 0 || refunded == 0 || retained == 0 || unlimited == 0 {
		t.Fatal("missing channel gate witnesses", rejected, refunded, retained, unlimited)
	}
}

func TestChannelGateConcurrentSlotsAndWaiterDrain(t *testing.T) {
	ResetChannelGates()
	t.Cleanup(ResetChannelGates)
	const id = 60132
	g := channelGateFor(id)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var admitted [16]*GateAdmission
	var queued [16]bool
	now := time.Now()
	for i := range admitted {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			admitted[i], _ = g.tryAcquire(3, 0, 0, 1, now)
			queued[i] = g.reserveWaiter(2)
		}()
	}
	close(start)
	wg.Wait()
	if g.inFlight != 3 || g.waiters != 2 {
		t.Fatalf("unexpected concurrent occupancy %d/%d", g.inFlight, g.waiters)
	}
	for _, ok := range queued {
		if ok {
			g.releaseWaiter()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	c := GateCandidate{ChannelID: id, MaxConcurrent: 3, QueueSize: 1}
	if ChannelGateWaitAnyOpen(ctx, []GateCandidate{c, c}, time.Second, func() bool {
		calls++
		if g.waiters != 1 {
			t.Fatalf("duplicate channel consumed %d queue slots", g.waiters)
		}
		cancel()
		return false
	}) || calls != 1 || g.waiters != 0 {
		t.Fatal("canceled wait did not drain", calls, g.waiters)
	}
	for _, a := range admitted {
		a.Release()
	}
	if g.inFlight != 0 || !ChannelGateWaitAnyOpen(context.Background(), []GateCandidate{c}, time.Second, nil) || g.waiters != 0 {
		t.Fatal("available slot did not wake/drain waiter")
	}
}
