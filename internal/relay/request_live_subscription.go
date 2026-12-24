package relay

import "context"

// SubscribeLiveView takes an authoritative snapshot and registers its follow-up
// stream at the very same boundary. Only changes AFTER the snapshot use the
// bounded queue; a large initial snapshot therefore cannot cause a reset loop.
// allow must be a pure predicate over immutable ticket scope and row metadata.
func SubscribeLiveView(ctx context.Context, allow func(*RequestState) bool) ([]*RequestState, <-chan StateFrame) {
	sub := &stateSubscription{
		out:   make(chan StateFrame, subscribeDeliveryBuffer),
		wake:  make(chan struct{}, 1),
		done:  make(chan struct{}),
		index: make(map[uint64]int),
		allow: allow,
	}
	stateMu.Lock()
	pruneFinishedStatesLocked(nowForLiveState())
	rows := make([]*RequestState, 0)
	for _, state := range stateRequests {
		if allow(state) {
			rows = append(rows, buildStateSnapshot(state))
		}
	}
	stateWatchers[sub] = struct{}{}
	stateMu.Unlock()
	go sub.pump(ctx)
	return rows, sub.out
}

// RemovedFromLiveView identifies an explicit capacity eviction, not a status
// transition. Durable history is unaffected.
func (s *RequestState) RemovedFromLiveView() bool {
	return s.removed
}
