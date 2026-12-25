package relay

import (
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/logimage"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// archiveBase64CompactStats measures a possibly line-folded base64 payload
// without allocating or copying. The returned compactLen is the encoded length
// after ASCII whitespace removal.
func archiveBase64CompactStats(payload string) (compactLen, pad int, folded bool) {
	var last, prev byte
	for i := 0; i < len(payload); i++ {
		c := payload[i]
		switch c {
		case ' ', '\t', '\r', '\n':
			folded = true
			continue
		}
		prev, last = last, c
		compactLen++
	}
	if compactLen == 0 {
		return 0, 0, folded
	}
	if last == '=' {
		pad = 1
		if prev == '=' {
			pad = 2
		}
	}
	if pad > compactLen {
		pad = compactLen
	}
	return compactLen, pad, folded
}

func archiveDecodedBase64Size(compactLen, pad int) int {
	n := compactLen - pad
	if n <= 0 {
		return 0
	}
	return n * 3 / 4
}

func archiveCompactBase64String(payload string, compactLen int) string {
	var b strings.Builder
	b.Grow(compactLen)
	for i := 0; i < len(payload); i++ {
		c := payload[i]
		switch c {
		case ' ', '\t', '\r', '\n':
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// captureBase64Payload registers a raw base64 image payload (e.g. images b64_json)
// without decoding it in the foreground. Folded payloads are measured before any
// compact copy, and the single owned copy is made only after the budget reserve.
func (a *archiveImageCapture) captureBase64Payload(payload string, kind, mime string, declaredSize int) (inner, reason string) {
	if payload == "" {
		return "", ""
	}
	compactLen, pad, folded := archiveBase64CompactStats(payload)
	if compactLen == 0 {
		return "", ""
	}
	decoded := archiveDecodedBase64Size(compactLen, pad)
	if decoded > logimage.MaxImageBytes || declaredSize > logimage.MaxImageBytes {
		return "", omitReasonTooLarge
	}
	if compactLen > logimage.AttachmentSlotBytes {
		return "", omitReasonAttachmentTooLarge
	}
	if len(a.entries) >= logimage.MaxImagesPerRequest {
		return "", omitReasonTooMany
	}
	if a.total+decoded > logimage.MaxBytesPerRequest {
		return "", omitReasonOverBudget
	}
	if !archiveStagingReserve(int64(compactLen)) {
		return "", omitReasonStorageBusy
	}
	next := fmt.Sprintf("[image pending: attachment %d]", a.nextOrdinal)
	if mime == "" {
		mime = "unknown"
	}
	var stored string
	if folded {
		stored = archiveCompactBase64String(payload, compactLen)
	} else {
		stored = strings.Clone(payload)
	}
	a.entries = append(a.entries, archiveImageEntry{
		ordinal:       a.nextOrdinal,
		placeholder:   next,
		payload:       stored,
		kind:          kind,
		mime:          strings.Clone(mime),
		declaredSize:  declaredSize,
		decodedSize:   decoded,
		reservedBytes: int64(compactLen),
	})
	a.total += decoded
	a.nextOrdinal++
	archiveAttachmentsSeen.Add(1)
	return next, ""
}

// archiveAttemptFromAttempts only selects an attempt that actually succeeded
// (and therefore reached upstream). Failed attempts are only selected by the
// caller after checking the real dispatch marker.
func archiveAttemptFromAttempts(attempts []dbmodel.ChannelAttempt) (int, bool) {
	if idx, ok := dbmodel.RelayLogFinalSuccessAttemptIndex(attempts); ok && attempts[idx].AttemptNum > 0 {
		return attempts[idx].AttemptNum, true
	}
	return 0, false
}

func archiveLastCountedAttempt(attempts []dbmodel.ChannelAttempt) (int, bool) {
	for i := len(attempts) - 1; i >= 0; i-- {
		if !dbmodel.RelayLogCountedChannelAttempt(attempts[i]) {
			continue
		}
		if attempts[i].AttemptNum > 0 {
			return attempts[i].AttemptNum, true
		}
	}
	return 0, false
}
