package relay

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/logimage"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 零等待异步归档侧通道（relay 侧接线）。
//
// 策略在请求入口只 Load 一次已发布指针（op.ArchivePolicySnapshot）；关闭时
// beginArchiveCapture 立即返回，不构造 DTO、不复制、不序列化、不入队、不启动
// worker、不读设置、不打新指标。开启时复用请求里已有的合法业务字段（日志副本
// 字符串/已解码图片字节），不在前台做 decode/sniff/hash/stat/Chtimes/写盘；
// 只把可见附件交给 logimage 有界 worker，归属写到 op.RelayLogAttachment。

const (
	omitReasonAttachmentTooLarge = "exceeds 64KiB attachment budget"
)

type archiveCaptureMeta struct {
	policy   *op.ArchivePolicy
	logID    int64
	userID   int
	apiKeyID int
	attempt  int
}

type archiveImageEntry struct {
	ordinal      int
	placeholder  string
	payload      string
	raw          []byte
	rawBytes     bool
	kind         string
	mime         string
	declaredSize int
	decodedSize  int
}

type archiveImageCapture struct {
	meta        archiveCaptureMeta
	field       string
	nextOrdinal int
	total       int
	entries     []archiveImageEntry
	attachments []dbmodel.RelayLogAttachment
}

// archiveSyncWriteHookForTest 只给负控测试注入「故意同步写盘」用；生产为 nil。
var archiveSyncWriteHookForTest func()

// 仅用于验收/排查的进程内计数（只在开启归档时递增；关闭路径保持 0）。
var (
	archiveCaptureBegins      atomic.Uint64
	archiveExtraReads         atomic.Uint64
	archiveAttachmentsSeen    atomic.Uint64
	archiveAttachmentsPending atomic.Uint64
	archiveAttachmentsOmitted atomic.Uint64
	archiveCallbackErrors     atomic.Uint64
	archiveLastWarnUnix       atomic.Int64
	archiveSaveLatencyNanos   atomic.Int64
	archiveSaveLatencyCount   atomic.Uint64
	archiveSaveLatencyLast    atomic.Int64
)

// ArchiveCaptureStats 返回本路新增的只读计数；测试用它证明 OFF 路径 hook/额外
// read/启动计数为 0。
type ArchiveCaptureStats struct {
	Begins               uint64
	ExtraReads           uint64
	Seen                 uint64
	Pending              uint64
	Omitted              uint64
	CallbackErrs         uint64
	WorkerStarts         uint64
	Saved                uint64
	SaveLatencyLastNanos int64
	SaveLatencyAvgNanos  int64
}

func ArchiveCaptureStatsSnapshot() ArchiveCaptureStats {
	return ArchiveCaptureStats{
		Begins:               archiveCaptureBegins.Load(),
		ExtraReads:           archiveExtraReads.Load(),
		Seen:                 archiveAttachmentsSeen.Load(),
		Pending:              archiveAttachmentsPending.Load(),
		Omitted:              archiveAttachmentsOmitted.Load(),
		CallbackErrs:         archiveCallbackErrors.Load(),
		WorkerStarts:         logimage.AttachmentStatsSnapshot().WorkerStarts,
		Saved:                archiveSaveLatencyCount.Load(),
		SaveLatencyLastNanos: archiveSaveLatencyLast.Load(),
		SaveLatencyAvgNanos: func() int64 {
			n := archiveSaveLatencyCount.Load()
			if n == 0 {
				return 0
			}
			return archiveSaveLatencyNanos.Load() / int64(n)
		}(),
	}
}

// beginArchiveCapture 是请求入口唯一的策略 Load。关闭时零分配/零锁/零系统调用；
// 开启时把已发布的不可变策略指针存到本请求 metrics，后续字段只查这份指针。
func (m *RelayMetrics) beginArchiveCapture() {
	if m == nil {
		return
	}
	p := op.ArchivePolicySnapshot()
	if p == nil || !p.Enabled || m.LogID <= 0 {
		return
	}
	m.archive = archiveCaptureMeta{
		policy:   p,
		logID:    m.LogID,
		userID:   m.UserID,
		apiKeyID: m.APIKeyID,
		attempt:  1,
	}
	m.upstreamBodyLog.archive = m.archive
	archiveCaptureBegins.Add(1)
}

func (m *RelayMetrics) setArchiveAttempt(attempt int) {
	if m == nil || m.archive.policy == nil || attempt <= 0 {
		return
	}
	m.archive.attempt = attempt
	m.upstreamBodyLog.archive.attempt = attempt
}

func (m *RelayMetrics) setArchiveAttemptFromAttempts(attempts []dbmodel.ChannelAttempt) {
	if m == nil || m.archive.policy == nil || len(attempts) == 0 {
		return
	}
	if idx, ok := dbmodel.RelayLogFinalSuccessAttemptIndex(attempts); ok && attempts[idx].AttemptNum > 0 {
		m.setArchiveAttempt(attempts[idx].AttemptNum)
		return
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].AttemptNum > 0 {
			m.setArchiveAttempt(attempts[i].AttemptNum)
			return
		}
	}
}

func newLogImageCaptureFor(field string, meta *archiveCaptureMeta) *imageCapture {
	if meta != nil && meta.policy != nil && meta.policy.Enabled && meta.logID > 0 {
		m := *meta
		return &imageCapture{archive: &archiveImageCapture{meta: m, field: field}}
	}
	return newLogImageCapture()
}

func (a *archiveImageCapture) recordOmitted(kind, mime string, size int, reason string) {
	now := time.Now().Unix()
	desc := dbmodel.RelayLogAttachment{
		LogID: a.meta.logID, Attempt: a.meta.attempt, Field: a.field, Ordinal: a.nextOrdinal,
		OwnerUserID: a.meta.userID, OwnerAPIKeyID: a.meta.apiKeyID, AuthGeneration: a.meta.policy.Generation,
		State: dbmodel.RelayLogAttachmentStateOmitted, Reason: reason, Kind: kind, Mime: mime,
		Size: int64(size), Time: now,
	}
	a.nextOrdinal++
	a.attachments = append(a.attachments, desc)
	archiveAttachmentsSeen.Add(1)
	archiveAttachmentsOmitted.Add(1)
}

func (a *archiveImageCapture) placeholder(kind, mime string, size int, raw string) string {
	if kind != "image" {
		return placeholderJSON(kind, mime, size)
	}
	inner, reason := a.captureWithMeta(raw, size, kind, mime)
	if inner != "" {
		return quoteLogString(inner)
	}
	if reason != "" {
		a.recordOmitted(kind, mime, size, reason)
		return omittedPlaceholderJSON(kind, mime, size, reason)
	}
	return placeholderJSON(kind, mime, size)
}

func (a *archiveImageCapture) captureWithMeta(raw string, declaredSize int, kind, mime string) (inner, reason string) {
	b64, ok := inlineBase64Payload(raw)
	if !ok {
		return "", ""
	}
	if decodedBase64SizeStr(b64) > logimage.MaxImageBytes || declaredSize > logimage.MaxImageBytes {
		return "", omitReasonTooLarge
	}
	if len(b64) > logimage.AttachmentSlotBytes {
		return "", omitReasonAttachmentTooLarge
	}
	if len(a.entries) >= logimage.MaxImagesPerRequest {
		return "", omitReasonTooMany
	}
	decoded := decodedBase64SizeStr(b64)
	if a.total+decoded > logimage.MaxBytesPerRequest {
		return "", omitReasonOverBudget
	}
	next := fmt.Sprintf("[image pending: attachment %d]", a.nextOrdinal)
	maxInnerLen := len(strings.TrimSpace(raw))
	if maxInnerLen >= 0 && len(next)+2 > maxInnerLen {
		return "", ""
	}
	a.entries = append(a.entries, archiveImageEntry{
		ordinal:      a.nextOrdinal,
		placeholder:  next,
		payload:      b64,
		kind:         kind,
		mime:         mime,
		declaredSize: declaredSize,
		decodedSize:  decoded,
	})
	a.total += decoded
	a.nextOrdinal++
	archiveAttachmentsSeen.Add(1)
	return next, ""
}

func (a *archiveImageCapture) captureDataURL(u string) string {
	if !strings.HasPrefix(u, "data:") {
		return ""
	}
	raw := quoteLogString(u)
	inner, reason := a.captureWithMeta(raw, 0, "image", "unknown")
	if inner == "" && reason != "" {
		a.recordOmitted("image", "unknown", 0, reason)
	}
	return inner
}

// registerRaw 接收 multipart 路径已经读出的图片字节；不在此处嗅探/哈希/入队，
// 只登记等 commit 时按最终可见性交给后台 worker（解码/哈希/写盘都在 worker）。
func (a *archiveImageCapture) registerRaw(data []byte, kind, mime string) (inner, reason string) {
	if len(data) == 0 {
		return "", ""
	}
	if len(data) > logimage.MaxImageBytes {
		return "", omitReasonTooLarge
	}
	if len(data) > logimage.AttachmentSlotBytes {
		return "", omitReasonAttachmentTooLarge
	}
	next := fmt.Sprintf("[image pending: attachment %d]", a.nextOrdinal)
	a.entries = append(a.entries, archiveImageEntry{
		ordinal:     a.nextOrdinal,
		placeholder: next,
		raw:         data,
		rawBytes:    true,
		kind:        kind,
		mime:        mime,
		decodedSize: len(data),
	})
	a.nextOrdinal++
	archiveAttachmentsSeen.Add(1)
	return next, ""
}

func (a *archiveImageCapture) commit(logged string) (string, []string) {
	if a == nil || len(a.entries) == 0 {
		return logged, nil
	}
	now := time.Now().Unix()
	for _, e := range a.entries {
		if !strings.Contains(logged, e.placeholder) {
			continue
		}
		desc := dbmodel.RelayLogAttachment{
			LogID:          a.meta.logID,
			Attempt:        a.meta.attempt,
			Field:          a.field,
			Ordinal:        e.ordinal,
			OwnerUserID:    a.meta.userID,
			OwnerAPIKeyID:  a.meta.apiKeyID,
			AuthGeneration: a.meta.policy.Generation,
			State:          dbmodel.RelayLogAttachmentStatePending,
			Kind:           e.kind,
			Mime:           e.mime,
			Size:           int64(e.decodedSize),
			Time:           now,
		}
		if e.mime == "unknown" {
			desc.Mime = ""
		}
		rowForCallback := desc
		cb := func(res logimage.AttachmentResult) {
			row := rowForCallback
			row.Time = now
			row.UpdatedAt = time.Now().Unix()
			if res.State == logimage.AttachmentResultSaved {
				row.State = dbmodel.RelayLogAttachmentStateSaved
				row.Reason = ""
				row.Hash = res.Hash
				row.Mime = res.Mime
				row.Size = res.Size
			} else {
				row.State = dbmodel.RelayLogAttachmentStateUnavailable
				row.Reason = res.Reason
				if res.Hash != "" {
					row.Hash = res.Hash
					row.Mime = res.Mime
					row.Size = res.Size
				}
			}
			if res.State == logimage.AttachmentResultSaved {
				archiveSaveLatencyNanos.Add(int64(res.Latency))
				archiveSaveLatencyLast.Store(int64(res.Latency))
				archiveSaveLatencyCount.Add(1)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := op.RecordArchiveAttachmentResult(ctx, row); err != nil {
				archiveCallbackErrors.Add(1)
				nowUnix := time.Now().Unix()
				prev := archiveLastWarnUnix.Load()
				if nowUnix-prev >= 10 && archiveLastWarnUnix.CompareAndSwap(prev, nowUnix) {
					log.Warnf("archive attachment result record failed: %v", err)
				}
			}
		}
		if archiveSyncWriteHookForTest != nil {
			archiveSyncWriteHookForTest()
		}
		var admitted bool
		var reason string
		if e.rawBytes {
			admitted, reason = logimage.SubmitAttachmentBytes(e.raw, false, cb)
		} else {
			admitted, reason = logimage.SubmitAttachment(e.payload, false, cb)
		}
		if admitted {
			desc.State = dbmodel.RelayLogAttachmentStatePending
			a.attachments = append(a.attachments, desc)
			archiveAttachmentsPending.Add(1)
			continue
		}
		omitReason := omitReasonStorageBusy
		if reason == "too_large" {
			omitReason = omitReasonAttachmentTooLarge
		}
		desc.State = dbmodel.RelayLogAttachmentStateOmitted
		desc.Reason = reason
		if desc.Reason == "" {
			desc.Reason = omitReason
		}
		a.attachments = append(a.attachments, desc)
		archiveAttachmentsOmitted.Add(1)
		displayMime := e.mime
		if displayMime == "" || displayMime == "unknown" {
			displayMime = "image/unknown"
		}
		omitted := fmt.Sprintf("[image omitted: %s, %s, %s]", displayMime, formatByteSize(e.decodedSize), omitReason)
		logged = strings.ReplaceAll(logged, e.placeholder, omitted)
	}
	a.entries = nil
	return logged, nil
}

func (c *imageCapture) takeAttachments() []dbmodel.RelayLogAttachment {
	if c == nil || c.archive == nil {
		return nil
	}
	out := c.archive.attachments
	c.archive.attachments = nil
	return out
}
