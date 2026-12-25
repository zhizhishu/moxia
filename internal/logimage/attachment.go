package logimage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 异步附件侧通道的有界额度：128 个额度 × 64KiB = 8MiB。
//
// 先占额度再复制：额度同时覆盖「正在复制 / 队中 / worker 处理中」，满载时
// SubmitAttachment 在复制之前直接拒绝并记原因计数，绝不阻塞转发、流、工具调用、
// 主日志、计费与归属。64KiB base64 只容约 48KiB 原图；更大的图标直接 omitted，
// 不假装完整。解码、校验、哈希、stat/Chtimes、磁盘余量与写盘全部在后台 worker。
const (
	AttachmentSlots      = 128
	AttachmentSlotBytes  = 64 << 10
	AttachmentTotalBytes = AttachmentSlots * AttachmentSlotBytes
	// AttachmentScratchCap 是 worker 解码/校验临时缓冲的额外封顶（不等于队列额度）。
	AttachmentScratchCap = 4 << 20
)

const (
	AttachmentResultSaved       = "saved"
	AttachmentResultUnavailable = "unavailable"
)

type AttachmentResult struct {
	State   string
	Reason  string
	Hash    string
	Mime    string
	Ext     string
	Size    int64
	Latency time.Duration
}

// AttachmentStats 是只读的进程内计数器（重启归零）。Off 路径不会读取或触碰。
type AttachmentStats struct {
	Admitted        uint64
	Saved           uint64
	Unavailable     uint64
	DroppedTotal    uint64
	DroppedFull     uint64
	DroppedTooBig   uint64
	DroppedShutdown uint64
	DroppedDecode   uint64
	DroppedDisk     uint64
	ScratchLimit    uint64
	ReservedSlots   int64
	ReservedBytes   int64
	ScratchBytes    int64
	WorkerStarts    uint64
}

var (
	attachmentAdmitted        atomic.Uint64
	attachmentSaved           atomic.Uint64
	attachmentUnavailable     atomic.Uint64
	attachmentDroppedTotal    atomic.Uint64
	attachmentDroppedFull     atomic.Uint64
	attachmentDroppedTooBig   atomic.Uint64
	attachmentDroppedShutdown atomic.Uint64
	attachmentDroppedDecode   atomic.Uint64
	attachmentDroppedDisk     atomic.Uint64
	attachmentScratchLimit    atomic.Uint64
	attachmentWorkerStarts    atomic.Uint64
	attachmentReservedSlots   atomic.Int64
	attachmentReservedBytes   atomic.Int64
	attachmentScratchBytes    atomic.Int64
	attachmentClosedFlag      atomic.Bool
	attachmentPause           atomic.Bool
	attachmentPauseRelease    = make(chan struct{}, 1)
)

type attachmentJob struct {
	payload    []byte
	dataURL    bool
	rawData    bool
	enqueuedAt time.Time
	onDone     func(AttachmentResult)
}

type attachmentQueueState struct {
	ch     chan attachmentJob
	done   chan struct{}
	closed bool
}

var (
	attachmentQueue  atomic.Pointer[attachmentQueueState]
	attachmentInitMu sync.Mutex
	attachmentSendMu sync.RWMutex

	attachmentWaitMu   sync.Mutex
	attachmentInflight int
	attachmentIdle     = closedAttachmentIdleChan()
)

func closedAttachmentIdleChan() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func attachmentBeginInflight() {
	attachmentWaitMu.Lock()
	if attachmentInflight == 0 {
		attachmentIdle = make(chan struct{})
	}
	attachmentInflight++
	attachmentWaitMu.Unlock()
}

func attachmentEndInflight() {
	attachmentWaitMu.Lock()
	attachmentInflight--
	if attachmentInflight == 0 {
		close(attachmentIdle)
	}
	attachmentWaitMu.Unlock()
}

func reserveAttachment(n int) bool {
	for {
		cur := attachmentReservedSlots.Load()
		if cur >= AttachmentSlots {
			return false
		}
		if attachmentReservedSlots.CompareAndSwap(cur, cur+1) {
			break
		}
	}
	for {
		cur := attachmentReservedBytes.Load()
		if cur+int64(n) > AttachmentTotalBytes {
			attachmentReservedSlots.Add(-1)
			return false
		}
		if attachmentReservedBytes.CompareAndSwap(cur, cur+int64(n)) {
			break
		}
	}
	return true
}

func releaseAttachment(n int) {
	attachmentReservedSlots.Add(-1)
	attachmentReservedBytes.Add(-int64(n))
}

func ensureAttachmentQueue() *attachmentQueueState {
	if q := attachmentQueue.Load(); q != nil {
		return q
	}
	attachmentInitMu.Lock()
	defer attachmentInitMu.Unlock()
	if attachmentClosedFlag.Load() {
		return nil
	}
	if q := attachmentQueue.Load(); q != nil {
		return q
	}
	q := &attachmentQueueState{
		ch:   make(chan attachmentJob, AttachmentSlots),
		done: make(chan struct{}),
	}
	attachmentQueue.Store(q)
	attachmentWorkerStarts.Add(1)
	go runAttachmentWorker(q)
	return q
}

func runAttachmentWorker(q *attachmentQueueState) {
	defer close(q.done)
	for j := range q.ch {
		for attachmentPause.Load() {
			<-attachmentPauseRelease
		}
		processAttachmentJob(j)
	}
}

func dropAttachment(counter *atomic.Uint64, reason string) (bool, string) {
	attachmentDroppedTotal.Add(1)
	if counter != nil {
		counter.Add(1)
	}
	return false, reason
}

// SubmitAttachment 把一段 base64 文本（或 data URL）交给有界异步附件队列。
// 先校验长度/占额度，成功后才复制 payload；满载/过大/停机直接返回 false 与原因，
// 不分配 job 数据、不阻塞调用方。onDone 在后台 worker 成功写盘或失败后调用。
func SubmitAttachment(payload string, dataURL bool, onDone func(AttachmentResult)) (bool, string) {
	n := len(payload)
	if n == 0 {
		return dropAttachment(nil, "empty")
	}
	if n > AttachmentSlotBytes {
		return dropAttachment(&attachmentDroppedTooBig, "too_large")
	}
	if attachmentClosedFlag.Load() {
		return dropAttachment(&attachmentDroppedShutdown, "shutdown")
	}
	if !reserveAttachment(n) {
		return dropAttachment(&attachmentDroppedFull, "queue_full")
	}
	buf := make([]byte, n)
	copy(buf, payload)
	attachmentBeginInflight()
	return enqueueAttachmentReserved(buf, dataURL, onDone)
}

// SubmitAttachmentBytes 与 SubmitAttachment 相同，但接受可变 []byte 输入；复制发生在
// 占额度之后，调用方随后覆盖源缓冲不会污染后台待写数据。
func SubmitAttachmentBytes(payload []byte, dataURL bool, onDone func(AttachmentResult)) (bool, string) {
	n := len(payload)
	if n == 0 {
		return dropAttachment(nil, "empty")
	}
	if n > AttachmentSlotBytes {
		return dropAttachment(&attachmentDroppedTooBig, "too_large")
	}
	if attachmentClosedFlag.Load() {
		return dropAttachment(&attachmentDroppedShutdown, "shutdown")
	}
	if !reserveAttachment(n) {
		return dropAttachment(&attachmentDroppedFull, "queue_full")
	}
	buf := make([]byte, n)
	copy(buf, payload)
	attachmentBeginInflight()
	return enqueueAttachmentReserved(buf, dataURL, onDone)
}

// SubmitAttachmentRaw 接收已解码图片字节（multipart 路径）；同样先占额度再复制，
// 嗅探/哈希/stat/Chtimes/写盘全部在后台 worker。
func SubmitAttachmentRaw(payload []byte, onDone func(AttachmentResult)) (bool, string) {
	n := len(payload)
	if n == 0 {
		return dropAttachment(nil, "empty")
	}
	if n > AttachmentSlotBytes {
		return dropAttachment(&attachmentDroppedTooBig, "too_large")
	}
	if attachmentClosedFlag.Load() {
		return dropAttachment(&attachmentDroppedShutdown, "shutdown")
	}
	if !reserveAttachment(n) {
		return dropAttachment(&attachmentDroppedFull, "queue_full")
	}
	buf := make([]byte, n)
	copy(buf, payload)
	attachmentBeginInflight()
	return enqueueAttachmentReservedMode(buf, false, true, onDone)
}

func enqueueAttachmentReserved(buf []byte, dataURL bool, onDone func(AttachmentResult)) (bool, string) {
	return enqueueAttachmentReservedMode(buf, dataURL, false, onDone)
}

func enqueueAttachmentReservedMode(buf []byte, dataURL, rawData bool, onDone func(AttachmentResult)) (bool, string) {
	q := ensureAttachmentQueue()
	if q == nil {
		releaseAttachment(len(buf))
		attachmentEndInflight()
		return dropAttachment(&attachmentDroppedShutdown, "shutdown")
	}
	attachmentSendMu.RLock()
	if q.closed {
		attachmentSendMu.RUnlock()
		releaseAttachment(len(buf))
		attachmentEndInflight()
		return dropAttachment(&attachmentDroppedShutdown, "shutdown")
	}
	select {
	case q.ch <- attachmentJob{payload: buf, dataURL: dataURL, rawData: rawData, enqueuedAt: time.Now(), onDone: onDone}:
		attachmentSendMu.RUnlock()
		attachmentAdmitted.Add(1)
		return true, ""
	default:
		attachmentSendMu.RUnlock()
		releaseAttachment(len(buf))
		attachmentEndInflight()
		return dropAttachment(&attachmentDroppedFull, "queue_full")
	}
}

func decodeAttachmentBase64(raw []byte) ([]byte, error) {
	s := string(raw)
	if idx := strings.Index(s, ","); strings.HasPrefix(s, "data:") && idx > 0 {
		meta := s[len("data:"):idx]
		if !strings.Contains(meta, ";base64") {
			return nil, errors.New("data url is not base64")
		}
		s = s[idx+1:]
	}
	if strings.ContainsAny(s, "\r\n\t ") {
		var b strings.Builder
		b.Grow(len(s))
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '\r', '\n', '\t', ' ':
			default:
				b.WriteByte(s[i])
			}
		}
		s = b.String()
	}
	if s == "" {
		return nil, errors.New("empty base64")
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func processAttachmentJob(j attachmentJob) {
	defer releaseAttachment(len(j.payload))
	defer attachmentEndInflight()

	estimate := int64(len(j.payload))
	if attachmentScratchBytes.Add(estimate) > AttachmentScratchCap {
		attachmentScratchBytes.Add(-estimate)
		attachmentScratchLimit.Add(1)
		finishAttachment(j, AttachmentResult{State: AttachmentResultUnavailable, Reason: "scratch_limit"})
		return
	}
	defer attachmentScratchBytes.Add(-estimate)

	var data []byte
	var err error
	if j.rawData {
		data = j.payload
	} else {
		data, err = decodeAttachmentBase64(j.payload)
	}
	if err != nil || len(data) == 0 {
		attachmentDroppedDecode.Add(1)
		finishAttachment(j, AttachmentResult{State: AttachmentResultUnavailable, Reason: "decode_failed"})
		return
	}
	if len(data) > AttachmentSlotBytes {
		finishAttachment(j, AttachmentResult{State: AttachmentResultUnavailable, Reason: "too_large"})
		return
	}
	mime, ext, ok := Sniff(data)
	if !ok {
		attachmentDroppedDecode.Add(1)
		finishAttachment(j, AttachmentResult{State: AttachmentResultUnavailable, Reason: "not_image"})
		return
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	if err := writeFile(job{dir: Dir(), hash: hash, ext: ext, data: data}); err != nil {
		if errors.Is(err, errImageDiskPressure) {
			attachmentDroppedDisk.Add(1)
			finishAttachment(j, AttachmentResult{State: AttachmentResultUnavailable, Reason: "disk_pressure", Hash: hash, Mime: mime, Ext: ext, Size: int64(len(data))})
			return
		}
		attachmentDroppedDisk.Add(1)
		log.Warnf("archive attachment write failed (%s): %v", hash[:12], err)
		finishAttachment(j, AttachmentResult{State: AttachmentResultUnavailable, Reason: "write_failed", Hash: hash, Mime: mime, Ext: ext, Size: int64(len(data))})
		return
	}
	finishAttachment(j, AttachmentResult{State: AttachmentResultSaved, Hash: hash, Mime: mime, Ext: ext, Size: int64(len(data))})
}

func finishAttachment(j attachmentJob, res AttachmentResult) {
	if !j.enqueuedAt.IsZero() {
		res.Latency = time.Since(j.enqueuedAt)
	}
	if res.State == AttachmentResultSaved {
		attachmentSaved.Add(1)
	} else {
		attachmentUnavailable.Add(1)
		attachmentDroppedTotal.Add(1)
	}
	if j.onDone != nil {
		func() {
			defer func() { _ = recover() }()
			j.onDone(res)
		}()
	}
}

// WaitAttachmentIdle 等所有已占额度的附件处理完；带 context 期限，绝不无界等待。
func WaitAttachmentIdle(ctx context.Context) error {
	attachmentWaitMu.Lock()
	ch := attachmentIdle
	attachmentWaitMu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ShutdownAttachments 停止接收新附件，并在 ctx 期限内排空已入队附件。
func ShutdownAttachments(ctx context.Context) error {
	attachmentInitMu.Lock()
	attachmentClosedFlag.Store(true)
	q := attachmentQueue.Load()
	if q != nil {
		attachmentSendMu.Lock()
		if !q.closed {
			q.closed = true
			close(q.ch)
		}
		attachmentSendMu.Unlock()
	}
	attachmentInitMu.Unlock()
	return WaitAttachmentIdle(ctx)
}

// PauseAttachmentWorkerForTest 让附件 worker 停住，便于确定性地填满 128 个额度。
func PauseAttachmentWorkerForTest() func() {
	attachmentPause.Store(true)
	return func() {
		attachmentPause.Store(false)
		select {
		case attachmentPauseRelease <- struct{}{}:
		default:
		}
	}
}

// AttachmentStatsSnapshot 读取只读计数（仅后台/测试使用；Off 路径不调用）。
func AttachmentStatsSnapshot() AttachmentStats {
	return AttachmentStats{
		Admitted:        attachmentAdmitted.Load(),
		Saved:           attachmentSaved.Load(),
		Unavailable:     attachmentUnavailable.Load(),
		DroppedTotal:    attachmentDroppedTotal.Load(),
		DroppedFull:     attachmentDroppedFull.Load(),
		DroppedTooBig:   attachmentDroppedTooBig.Load(),
		DroppedShutdown: attachmentDroppedShutdown.Load(),
		DroppedDecode:   attachmentDroppedDecode.Load(),
		DroppedDisk:     attachmentDroppedDisk.Load(),
		ScratchLimit:    attachmentScratchLimit.Load(),
		ReservedSlots:   attachmentReservedSlots.Load(),
		ReservedBytes:   attachmentReservedBytes.Load(),
		ScratchBytes:    attachmentScratchBytes.Load(),
		WorkerStarts:    attachmentWorkerStarts.Load(),
	}
}

// ResetAttachmentStatsForTest 清空计数（测试隔离用；调用前应先 WaitAttachmentIdle）。
func ResetAttachmentStatsForTest() {
	attachmentAdmitted.Store(0)
	attachmentSaved.Store(0)
	attachmentUnavailable.Store(0)
	attachmentDroppedTotal.Store(0)
	attachmentDroppedFull.Store(0)
	attachmentDroppedTooBig.Store(0)
	attachmentDroppedShutdown.Store(0)
	attachmentDroppedDecode.Store(0)
	attachmentDroppedDisk.Store(0)
	attachmentScratchLimit.Store(0)
	attachmentWorkerStarts.Store(0)
}

// ReopenAttachmentWorkerForTest 在 ShutdownAttachments 后重新允许测试提交。
func ReopenAttachmentWorkerForTest() {
	attachmentInitMu.Lock()
	defer attachmentInitMu.Unlock()
	attachmentSendMu.Lock()
	attachmentQueue.Store(nil)
	attachmentClosedFlag.Store(false)
	attachmentSendMu.Unlock()
}
