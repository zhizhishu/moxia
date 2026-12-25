package relay

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/logimage"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 零等待异步归档侧通道（relay 侧接线）。
//
// 策略在请求入口只 Load 一次已发布指针（op.ArchivePolicySnapshot）；关闭时
// beginArchiveCapture 立即返回，不构造 DTO、不复制、不序列化、不入队、不启动
// worker、不读设置、不打新指标。开启时复用请求里已有的合法业务字段（日志副本
// 字符串/已解码图片字节），不在前台做 decode/sniff/hash/stat/Chtimes/写盘；
// 只把可见附件暂存在有界内存表，日志组装时再按正式 logID/attempt 交给
// logimage 有界 worker，归属写到 op.RelayLogAttachment。

const (
	omitReasonAttachmentTooLarge = "exceeds 64KiB attachment budget"
)

type archiveCaptureMeta struct {
	policy   *op.ArchivePolicy
	logID    int64
	userID   int
	apiKeyID int
	attempt  int
	// snapshotted distinguishes an explicit OFF snapshot from an uninitialized
	// meta that has not read the global policy yet.
	snapshotted bool
	// lifecycle retains minimal terminal descriptors for this request even if
	// the bounded process-wide terminal table overflows.
	lifecycle *archiveCaptureLifecycle
	// dispatchChecked/dispatched bind attachment attempt attribution to the real
	// upstream dispatch marker rather than assuming attempt=1.
	dispatchChecked bool
	dispatched      bool
}

type archiveImageEntry struct {
	ordinal       int
	placeholder   string
	payload       string
	raw           []byte
	rawBytes      bool
	kind          string
	mime          string
	declaredSize  int
	decodedSize   int
	reservedBytes int64
}

type archiveImageCapture struct {
	meta        archiveCaptureMeta
	field       string
	nextOrdinal int
	total       int
	entries     []archiveImageEntry
	omitted     []archiveStagedEntry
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
	StagingBatches       int
	StagingBytes         int64
	StagingEvicted       uint64
	StagingExpired       uint64
}

func ArchiveCaptureStatsSnapshot() ArchiveCaptureStats {
	batches, bytes := archiveStagingSnapshot()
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
		StagingBatches: batches,
		StagingBytes:   bytes,
		StagingEvicted: archiveStagingEvicted.Load(),
		StagingExpired: archiveStagingExpired.Load(),
	}
}

// beginArchiveCapture 是请求入口唯一的策略 Load。关闭时零分配/零锁/零系统调用；
// 开启时把已发布的不可变策略指针存到本请求 metrics，后续字段只查这份指针。
func (m *RelayMetrics) beginArchiveCapture() {
	m.beginArchiveCaptureWithPolicy(op.ArchivePolicySnapshot())
}

// beginArchiveCaptureWithPolicy 使用请求入口处已经拍下的不可变策略快照，
// 避免慢读体/选路期间翻转开关把 OFF 请求套上归档或把 ON 请求丢掉。
func (m *RelayMetrics) beginArchiveCaptureWithPolicy(p *op.ArchivePolicy) {
	if m == nil {
		return
	}
	if p == nil || !p.Enabled || m.LogID <= 0 {
		m.archive = archiveCaptureMeta{snapshotted: true}
		m.upstreamBodyLog.archive = m.archive
		return
	}
	lc := newArchiveCaptureLifecycle()
	m.archive = archiveCaptureMeta{
		policy:      p,
		logID:       m.LogID,
		userID:      m.UserID,
		apiKeyID:    m.APIKeyID,
		snapshotted: true,
		lifecycle:   lc,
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
	if m == nil || m.archive.policy == nil {
		return
	}
	dispatched := !m.attemptDispatchAt.IsZero() || m.attemptDispatchUnobserved
	m.archive.dispatchChecked = true
	m.archive.dispatched = dispatched
	m.upstreamBodyLog.archive.dispatchChecked = true
	m.upstreamBodyLog.archive.dispatched = dispatched
	if idx, ok := dbmodel.RelayLogFinalSuccessAttemptIndex(attempts); ok && attempts[idx].AttemptNum > 0 {
		m.setArchiveAttempt(attempts[idx].AttemptNum)
		return
	}
	if !dispatched {
		return
	}
	if attempt, ok := archiveLastCountedAttempt(attempts); ok {
		m.setArchiveAttempt(attempt)
	}
}

func newLogImageCaptureFor(field string, meta *archiveCaptureMeta) *imageCapture {
	if meta != nil && !meta.snapshotted && meta.policy == nil {
		// Uninitialized meta (callers outside the chat entry): snapshot ON/OFF once
		// and store it back so later field captures cannot be retrofitted by a
		// mid-request switch flip.
		p := op.ArchivePolicySnapshot()
		m := *meta
		m.snapshotted = true
		if p != nil && p.Enabled {
			m.policy = p
		} else {
			m.policy = nil
		}
		*meta = m
	}
	if meta != nil && meta.policy != nil && meta.policy.Enabled {
		if meta.lifecycle == nil {
			meta.lifecycle = newArchiveCaptureLifecycle()
		}
		m := *meta
		return &imageCapture{archive: &archiveImageCapture{meta: m, field: field}}
	}
	return newLogImageCapture()
}

func (a *archiveImageCapture) recordOmitted(kind, mime string, size int, reason string) {
	now := time.Now().Unix()
	a.omitted = append(a.omitted, archiveStagedEntry{
		field:          a.field,
		ordinal:        a.nextOrdinal,
		kind:           kind,
		mime:           strings.Clone(mime),
		state:          dbmodel.RelayLogAttachmentStateOmitted,
		reason:         reason,
		decodedSize:    size,
		time:           now,
		omittedCounted: true,
	})
	a.nextOrdinal++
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
	if declaredSize > logimage.MaxImageBytes || len(raw) > archiveMaxRawPayloadBytes {
		return "", omitReasonTooLarge
	}
	b64, ok, tooLarge := archiveInlineBase64Payload(raw, logimage.AttachmentSlotBytes)
	if tooLarge {
		return "", omitReasonAttachmentTooLarge
	}
	if !ok {
		return "", ""
	}
	decoded := decodedBase64SizeStr(b64)
	if decoded > logimage.MaxImageBytes {
		return "", omitReasonTooLarge
	}
	if len(b64) > logimage.AttachmentSlotBytes {
		return "", omitReasonAttachmentTooLarge
	}
	if len(a.entries) >= logimage.MaxImagesPerRequest {
		return "", omitReasonTooMany
	}
	if a.total+decoded > logimage.MaxBytesPerRequest {
		return "", omitReasonOverBudget
	}
	next := fmt.Sprintf("[image pending: attachment %d]", a.nextOrdinal)
	maxInnerLen := len(strings.TrimSpace(raw))
	if len(next)+2 > maxInnerLen {
		return "", ""
	}
	if !archiveStagingReserve(int64(len(b64))) {
		return "", omitReasonStorageBusy
	}
	a.entries = append(a.entries, archiveImageEntry{
		ordinal:       a.nextOrdinal,
		placeholder:   next,
		payload:       strings.Clone(b64),
		kind:          kind,
		mime:          strings.Clone(mime),
		declaredSize:  declaredSize,
		decodedSize:   decoded,
		reservedBytes: int64(len(b64)),
	})
	a.total += decoded
	a.nextOrdinal++
	archiveAttachmentsSeen.Add(1)
	return next, ""
}

func (a *archiveImageCapture) captureDataURLPayload(u string, kind, declaredMime string, declaredSize, maxInnerLen int) (inner, reason string) {
	payload, parsedMime, ok, tooLarge := archiveParseDataURLString(u, logimage.AttachmentSlotBytes)
	if tooLarge {
		return "", omitReasonAttachmentTooLarge
	}
	if !ok {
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
	next := fmt.Sprintf("[image pending: attachment %d]", a.nextOrdinal)
	if maxInnerLen >= 0 && len(next)+2 > maxInnerLen {
		return "", ""
	}
	mime := declaredMime
	if strings.TrimSpace(mime) == "" {
		mime = parsedMime
	}
	if strings.TrimSpace(mime) == "" {
		mime = "unknown"
	}
	if !archiveStagingReserve(int64(len(payload))) {
		return "", omitReasonStorageBusy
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

func (a *archiveImageCapture) captureDataURL(u string) string {
	return a.captureDataURLString(u)
}

func (a *archiveImageCapture) captureDataURLString(u string) string {
	if !strings.HasPrefix(u, "data:") {
		return ""
	}
	if len(u) > archiveMaxRawPayloadBytes {
		a.recordOmitted("image", "unknown", 0, omitReasonTooLarge)
		return ""
	}
	inner, reason := a.captureDataURLPayload(u, "image", "", 0, len(u)+2)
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
	if len(a.entries) >= logimage.MaxImagesPerRequest {
		return "", omitReasonTooMany
	}
	if a.total+len(data) > logimage.MaxBytesPerRequest {
		return "", omitReasonOverBudget
	}
	next := fmt.Sprintf("[image pending: attachment %d]", a.nextOrdinal)
	if !archiveStagingReserve(int64(len(data))) {
		return "", omitReasonStorageBusy
	}
	raw := make([]byte, len(data))
	copy(raw, data)
	a.entries = append(a.entries, archiveImageEntry{
		ordinal:       a.nextOrdinal,
		placeholder:   next,
		raw:           raw,
		rawBytes:      true,
		kind:          kind,
		mime:          strings.Clone(mime),
		decodedSize:   len(data),
		reservedBytes: int64(len(data)),
	})
	a.total += len(data)
	a.nextOrdinal++
	archiveAttachmentsSeen.Add(1)
	return next, ""
}

// registerDataURLBytes 登记 multipart 文本字段里的 data URL：只解析头部与长度
// 预算，不在前台 base64 解码。
func (a *archiveImageCapture) registerDataURLBytes(data []byte, declaredType string, totalSize int64) (inner, reason string) {
	if totalSize > int64(archiveMaxRawPayloadBytes) {
		return "", omitReasonTooLarge
	}
	if totalSize > int64(logimage.AttachmentSlotBytes)+archiveMaxDataURLHeaderBytes {
		return "", omitReasonAttachmentTooLarge
	}
	u := string(data)
	if int64(len(u)) < totalSize {
		return "", omitReasonAttachmentTooLarge
	}
	return a.captureDataURLPayload(u, "image", declaredType, int(totalSize), -1)
}

func archiveOmittedInner(kind, mime string, size int, reason string) string {
	displayMime := mime
	if displayMime == "" || displayMime == "unknown" {
		displayMime = "image/unknown"
	}
	return fmt.Sprintf("[image omitted: %s, %s, %s]", displayMime, formatByteSize(size), reason)
}

func (a *archiveImageCapture) commit(logged string) (string, []string) {
	if a == nil {
		return logged, nil
	}
	staged := make([]archiveStagedEntry, 0, len(a.omitted)+len(a.entries))
	staged = append(staged, a.omitted...)
	a.omitted = nil
	now := time.Now().Unix()
	for _, e := range a.entries {
		if !strings.Contains(logged, e.placeholder) {
			archiveStagingRelease(e.reservedBytes)
			continue
		}
		entry := archiveStagedEntry{
			field:         a.field,
			ordinal:       e.ordinal,
			kind:          e.kind,
			mime:          e.mime,
			state:         dbmodel.RelayLogAttachmentStatePending,
			payload:       e.payload,
			raw:           e.raw,
			rawBytes:      e.rawBytes,
			decodedSize:   e.decodedSize,
			placeholder:   e.placeholder,
			time:          now,
			reservedBytes: e.reservedBytes,
		}
		staged = append(staged, entry)
	}
	a.entries = nil
	if len(staged) == 0 {
		return logged, nil
	}
	token := storeArchiveStagedBatch(a.meta, staged)
	if token == "" {
		for _, e := range staged {
			if e.state == dbmodel.RelayLogAttachmentStatePending {
				archiveStagingRelease(e.reservedBytes)
			}
		}
		return logged, nil
	}
	return logged, []string{token}
}

func (c *imageCapture) takeAttachments() []dbmodel.RelayLogAttachment {
	return nil
}
