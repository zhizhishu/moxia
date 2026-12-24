package op

import (
	"sync"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// Direct fixture insertion deliberately permits over-budget queues for tests
// of defensive batch truncation and no-persistence trimming.
func (q *relayPendingRing) add(rows ...model.RelayLog) {
	for _, row := range rows {
		q.push(row, relayLogPendingBytesOf(row))
	}
}

func relayRingForTest(rows []model.RelayLog) relayPendingRing {
	var q relayPendingRing
	q.add(rows...)
	return q
}

func TestRelayPendingWrapDuplicateGenerationAndOversize(t *testing.T) {
	var q relayPendingRing
	row := model.RelayLog{ID: 42, ResponseContent: "old"}
	for range relayLogPendingMaxSize {
		q.admit(row, relayLogPendingBytesOf(row))
	}
	old, watermark := q.batch()
	if dropped, reason := q.admit(row, relayLogPendingByteBudget+1); dropped != 1 || reason != relayLogDropReasonBytes || q.seq != watermark {
		t.Fatalf("oversized row perturbed full ring: %d/%q seq=%d", dropped, reason, q.seq)
	}
	row.ResponseContent = "new"
	// Reuse all slots, including both endpoints and the same logical ID.
	for range relayLogPendingMaxSize + 2 {
		if dropped, reason := q.admit(row, relayLogPendingBytesOf(row)); dropped != 1 || reason != relayLogDropReasonRows {
			t.Fatalf("admission loss: %d/%q", dropped, reason)
		}
	}
	q.finish(watermark)
	if q.n != relayLogPendingMaxSize || q.bytes != int64(q.n)*relayLogPendingBytesOf(row) {
		t.Fatalf("ABA completion changed newer entries: rows=%d bytes=%d", q.n, q.bytes)
	}
	for i, current := range q.rows {
		if current.ResponseContent != "new" || old[i].ResponseContent != "old" || q.slot(i).seq <= watermark {
			t.Fatalf("slot %d or immutable held batch changed", i)
		}
	}
	_, end := q.batch()
	q.finish(end)
	for i, s := range q.slots {
		if s.seq != 0 || s.row.ResponseContent != "" || s.bytes != 0 {
			t.Fatalf("slot %d retained evicted payload", i)
		}
	}
}

func TestRelayPendingConcurrentAdmissionAndSnapshots(t *testing.T) {
	resetRelayLogQueueForTest(t)
	var wg sync.WaitGroup
	for worker := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 5 {
				relayLogAddPending(model.RelayLog{ID: int64(worker*5 + j + 1)})
			}
			relayLogCacheLock.Lock()
			rows, through := relayLogCache.batch()
			for i := 1; i < len(rows); i++ {
				if relayLogCache.slot(i-1).seq >= relayLogCache.slot(i).seq || relayLogCache.slot(i).seq > through {
					t.Error("snapshot not in admission order")
					break
				}
			}
			relayLogCacheLock.Unlock()
		}()
	}
	wg.Wait()
	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()
	if relayLogCache.n != 500 || relayLogPendingDropped != 500 || relayLogCache.bytes != 500*relayLogPendingRowOverhead {
		t.Fatalf("concurrent accounting: n=%d drops=%d bytes=%d", relayLogCache.n, relayLogPendingDropped, relayLogCache.bytes)
	}
}
