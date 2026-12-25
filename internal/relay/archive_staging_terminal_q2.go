package relay

import (
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

const (
	archiveStagingReasonExpired      = "staging_expired"
	archiveStagingReasonEvicted      = "staging_evicted"
	archiveStagingTerminalMaxBatches = 1024
)

// archiveStagingTerminals keeps bounded minimal terminal descriptors for
// batches evicted/expired before promotion. Payload bytes are dropped, but the
// placeholders can still be rewritten to omitted and attachment rows emitted
// when the request eventually saves its log.
var archiveStagingTerminals = make(map[uint64]*archiveStagedBatch)

func archiveStageMoveToTerminalLocked(id uint64, b *archiveStagedBatch, reason string) {
	if b == nil {
		return
	}
	archiveStagingRelease(b.bytes)
	b.bytes = 0
	for i := range b.entries {
		e := &b.entries[i]
		if e.state != dbmodel.RelayLogAttachmentStatePending {
			continue
		}
		e.state = dbmodel.RelayLogAttachmentStateOmitted
		e.reason = reason
		e.payload = ""
		e.raw = nil
		e.rawBytes = false
		e.reservedBytes = 0
		e.omittedCounted = false
	}
	archiveLifecycleMarkTerminalLocked(b, reason)
	if len(archiveStagingTerminals) >= archiveStagingTerminalMaxBatches {
		var oldestID uint64
		var oldestTime time.Time
		for tid, tb := range archiveStagingTerminals {
			if oldestID == 0 || tb.createdAt.Before(oldestTime) {
				oldestID, oldestTime = tid, tb.createdAt
			}
		}
		if oldestID != 0 {
			delete(archiveStagingTerminals, oldestID)
		}
	}
	archiveStagingTerminals[id] = b
}
