package model_audit

import (
	"fmt"
	"sync"
)

// One process-wide gate for manual, queue, hlwy and creative execution. Keys are
// channel + upstream model, so unrelated audits never block one another.
var modelAuditInFlight sync.Map

// SlotKey retains the unambiguous NUL-separated key used by compatibility tests.
func SlotKey(channelID int, upstreamModel string) string {
	return fmt.Sprintf("%d\x00%s", channelID, upstreamModel)
}

// AcquireSlot refuses concurrent work without waiting or spending tokens. Always
// defer a successful release; a refused release is harmless. Release is idempotent
// even after a new owner acquires the same key.
func AcquireSlot(channelID int, upstreamModel string) (release func(), ok bool) {
	key := SlotKey(channelID, upstreamModel)
	if _, loaded := modelAuditInFlight.LoadOrStore(key, struct{}{}); loaded {
		return func() {}, false
	}
	var once sync.Once
	return func() { once.Do(func() { modelAuditInFlight.Delete(key) }) }, true
}

// Twenty 30-second yields bound local contention without consuming attempts.
const modelAuditYieldCap = 20

var yields = struct {
	sync.Mutex
	counts map[int64]int
}{counts: make(map[int64]int)}

func noteModelAuditYield(resultID int64) int {
	yields.Lock()
	defer yields.Unlock()
	yields.counts[resultID]++
	return yields.counts[resultID]
}

func clearModelAuditYield(resultID int64) {
	yields.Lock()
	defer yields.Unlock()
	delete(yields.counts, resultID)
}
