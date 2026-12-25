package relay

import (
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/logimage"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// captureBase64Payload registers a raw base64 image payload (e.g. images b64_json)
// without decoding it in the foreground. The worker decodes and sniffs it later.
func (a *archiveImageCapture) captureBase64Payload(payload string, kind, mime string, declaredSize int) (inner, reason string) {
	if payload == "" {
		return "", ""
	}
	decoded := decodedBase64SizeStr(payload)
	if decoded > logimage.MaxImageBytes || declaredSize > logimage.MaxImageBytes {
		return "", omitReasonTooLarge
	}
	if len(payload) > logimage.AttachmentSlotBytes {
		return "", omitReasonAttachmentTooLarge
	}
	if len(a.entries) >= logimage.MaxImagesPerRequest {
		return "", omitReasonTooMany
	}
	if a.total+decoded > logimage.MaxBytesPerRequest {
		return "", omitReasonOverBudget
	}
	if !archiveStagingReserve(int64(len(payload))) {
		return "", omitReasonStorageBusy
	}
	next := fmt.Sprintf("[image pending: attachment %d]", a.nextOrdinal)
	if mime == "" {
		mime = "unknown"
	}
	a.entries = append(a.entries, archiveImageEntry{
		ordinal:       a.nextOrdinal,
		placeholder:   next,
		payload:       strings.Clone(payload),
		kind:          kind,
		mime:          strings.Clone(mime),
		declaredSize:  declaredSize,
		decodedSize:   decoded,
		reservedBytes: int64(len(payload)),
	})
	a.total += decoded
	a.nextOrdinal++
	archiveAttachmentsSeen.Add(1)
	return next, ""
}

// archiveAttemptFromAttempts selects the attempt number of the last real
// dispatch. Skipped/circuit-break/raced-out rows never actually sent bytes and
// must not steal the attachment attempt number from the real send.
func archiveAttemptFromAttempts(attempts []dbmodel.ChannelAttempt) (int, bool) {
	if idx, ok := dbmodel.RelayLogFinalSuccessAttemptIndex(attempts); ok && attempts[idx].AttemptNum > 0 {
		return attempts[idx].AttemptNum, true
	}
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
