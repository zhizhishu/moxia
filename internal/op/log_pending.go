package op

import (
	"encoding/json"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// relayLogAddPending 把日志放进待落库队列, 必要时唤醒后台 flusher(由 task.Init 经
// RelayLogFlusherStart 启动, 这里绝不偷偷拉起协程——见该函数注释)。
// 队列封顶后丢最旧的: DB 卡死时请求还在源源不断地来, 不淘汰就是无上限吃内存。
//
// 封顶有两条，先到先用：
//   - 行数：relayLogPendingMaxSize；
//   - 字节：relayLogPendingByteBudget（保守估値，见 relayLogPendingBytesOf）。
//
// 任一条超了就从队头丢，并记 dropped + 原因(bytes/rows)，告警仍按 relayLogDropWarnInterval 限频。
// 全程只持 relayLogCacheLock，无 I/O、无等待——请求路径不会因此阻塞。
func relayLogAddPending(relayLog model.RelayLog) {
	rowBytes := relayLogPendingBytesOf(relayLog)

	relayLogCacheLock.Lock()
	dropped, reason := relayLogCache.admit(relayLog, rowBytes)
	relayLogPendingDropped += int64(dropped)
	warn := false
	if dropped > 0 && time.Since(relayLogDropWarnAt) >= relayLogDropWarnInterval {
		relayLogDropWarnAt = time.Now()
		warn = true
	}
	pending := relayLogCache.n
	pendingBytes := relayLogCache.bytes
	totalDropped := relayLogPendingDropped
	relayLogCacheLock.Unlock()

	if warn {
		log.Warnf("relay log flush is falling behind: dropped %d cached logs (reason=%s, pending rows=%d/%d, pending bytes=%d/%d, dropped total %d)",
			dropped, reason, pending, relayLogPendingMaxSize, pendingBytes, relayLogPendingByteBudget, totalDropped)
	}
	if pending >= relayLogFlushBatchSize {
		relayLogFlushNotify()
	}
}

// relayLogPendingBytesOf 估算一条待落库日志在内存里**保留**的 payload 字节数。
//
// 它是给请求路径用的廉价估计器，与 relayLogApproxBytes（落库字节口径，带 json.Marshal）
// 是两回事：
//   - **零分配、零 I/O、不 marshal**，只是几十次 len()；
//   - 包含不落库但占内存的东西：ImageHashes（gorm:"-"）以及 PassiveSummary / PassiveProbes /
//     PassiveSource（无论是否写库，它们都跟着 RelayLog 在内存里活到落库那一刻）；
//   - 无界的 string 与 slice 全部逐项计入，**不用定额代替**；有界的短列归一进
//     relayLogPendingRowOverhead。
//
// 口径是带固定余量的 payload 估值，不是 heap 占用上界：字符串可能与其他日志共享底层数组、
// slice 容量可能大于长度、GC 未回收的死人也会暂时留着。这些都不在这里算，也没必要算。
func relayLogPendingBytesOf(relayLog model.RelayLog) int64 {
	n := int64(relayLogPendingRowOverhead)

	// 可能任意大的列。
	n += int64(len(relayLog.RequestContent))
	n += int64(len(relayLog.ResponseContent))
	n += int64(len(relayLog.UpstreamRequestBody))
	n += int64(len(relayLog.Error))
	n += int64(len(relayLog.ModelAuditReport))

	// 身长有界但条数不定的短列：逐个 len 只花几纳秒，算漏了反而会让估値偏小。
	// 刻意不写成 `for _, s := range []string{...}`——那样每次调用都要看逃逸分析脸色，
	// 而这里的硬要求是零分配，直接相加最稳。
	n += int64(
		len(relayLog.RequestIP) + len(relayLog.RequestUserAgent) + len(relayLog.RequestEndpoint) +
			len(relayLog.RequestPath) + len(relayLog.RequestModelName) + len(relayLog.RequestAPIKeyName) +
			len(relayLog.UserName) + len(relayLog.ReasoningEffort) + len(relayLog.ChannelName) +
			len(relayLog.ChannelKeyRemark) + len(relayLog.ActualModelName) + len(relayLog.UpstreamResponseModel) +
			len(relayLog.UpstreamSystemFingerprint) + len(relayLog.UpstreamServiceTier) +
			len(relayLog.UpstreamMismatchCode) + len(relayLog.ModelFamilyVerdict) + len(relayLog.ModelVendorHint) +
			len(relayLog.ModelAuditVerdict) + len(relayLog.ModelAuditTrigger) +
			len(relayLog.ErrorCode) + len(relayLog.ErrorStrategy) +
			len(relayLog.SessionKey) + len(relayLog.SessionSource) +
			len(relayLog.UsageSource) + len(relayLog.UsageMissingReason) + len(relayLog.PromptOverrideMode) +
			len(relayLog.AccessPlanSlug) + len(relayLog.AccessPlanName) + len(relayLog.RouteProfileName) +
			len(relayLog.BillingProfileName) + len(relayLog.BillingModel))
	for _, s := range relayLog.PromptOverrideSources {
		n += int64(len(s)) + 16
	}

	// 图片哈希：gorm:"-" 不落库，但落库前确实在内存里（最多 MaxImagesPerRequest 个）。
	for _, h := range relayLog.ImageHashes {
		n += int64(len(h)) + 16
	}

	// 尝试链：每条 10 个短字符串 + 结构头。
	for i := range relayLog.Attempts {
		a := &relayLog.Attempts[i]
		n += 128 + int64(len(a.ChannelName)+len(a.ModelName)+len(a.UpstreamPath)+len(a.Endpoint)+
			len(a.Capability)+len(a.ProxySource)+len(a.ProxyScheme)+len(a.ProxyTarget)+
			len(a.Msg)+len(a.OutputIncompleteReason))
		n += relayLogPendingCacheSummaryBytes(a.CacheSummary)
	}

	// Metadata is bounded separately; charge each retained failure document
	// by its actual in-memory length without serializing on the relay path.
	if info := relayLog.DebugInfo; info != nil {
		n += model.RelayLogDebugMaxTotalBytes + 512
		for i := range info.Calls {
			n += int64(len(info.Calls[i].ErrorBody))
		}
	}

	// 被动观察三层：都不依赖 json.Marshal，但都有自己的 slice/string。
	if s := relayLog.PassiveSummary; s != nil {
		n += 128 + int64(len(s.Version)+len(s.Status)+len(s.Reason)+len(s.Language))
		if s.Features != nil {
			n += 128 + int64(len(s.Features.ServiceTier))
		}
	}
	for i := range relayLog.PassiveProbes {
		f := &relayLog.PassiveProbes[i]
		n += 128 + int64(len(f.Code)+len(f.Title)+len(f.Severity)+len(f.Confidence))
		remaining := 4096
		n += relayLogEvidenceBytes(f.Evidence, 0, &remaining)
	}
	if src := relayLog.PassiveSource; src != nil {
		n += 128
		for _, s := range src.CounterEvidence {
			n += int64(len(s)) + 16
		}
		for _, s := range src.Signals {
			n += int64(len(s)) + 16
		}
		for _, s := range src.HeaderFamilies {
			n += int64(len(s)) + 16
		}
		for i := range src.Hints {
			h := &src.Hints[i]
			n += 96 + int64(len(h.Platform)+len(h.Strength)+len(h.Code)+len(h.Evidence))
		}
	}

	return n
}

// relayLogPendingCacheSummaryBytes 估算一条尝试上的断点摘要占用：结构头 + 每个槽的
// 四个短字符串。紧凑口径（几十字节/槽）：BodyBytes 是出站字节数，不是这份摘要的长度，
// 绝不能按它计内存，否则一个大请求就能把整条待落库预算吃掉。
func relayLogPendingCacheSummaryBytes(summary *model.OutboundCacheSummary) int64 {
	if summary == nil {
		return 0
	}
	n := int64(80) + int64(len(summary.Status))
	for i := range summary.Slots {
		slot := &summary.Slots[i]
		n += 32 + int64(len(slot.Path)+len(slot.BlockType)+len(slot.CacheType)+len(slot.TTL))
	}
	return n
}

// relayLogEvidenceBytes counts JSON-shaped probe evidence without allocating.
// The depth/node limits also bound work for malformed cyclic or oversized input.
// Unknown shapes conservatively reject the row instead of understating payload.
func relayLogEvidenceBytes(value any, depth int, remaining *int) int64 {
	if depth > 8 || *remaining <= 0 {
		return relayLogPendingByteBudget + 1
	}
	*remaining--
	var n int64
	switch value := value.(type) {
	case nil:
		return 0
	case string:
		return int64(len(value)) + 16
	case []byte:
		return int64(len(value)) + 24
	case json.Number:
		return int64(len(value)) + 16
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return 16
	case []string:
		n = 24
		for _, item := range value {
			n += int64(len(item)) + 16
			if n > relayLogPendingByteBudget {
				return n
			}
		}
	case []any:
		n = 24
		for _, item := range value {
			n += 16 + relayLogEvidenceBytes(item, depth+1, remaining)
			if n > relayLogPendingByteBudget {
				return n
			}
		}
	case map[string]any:
		n = 48
		for key, item := range value {
			n += int64(len(key)) + 96 + relayLogEvidenceBytes(item, depth+1, remaining)
			if n > relayLogPendingByteBudget {
				return n
			}
		}
	default:
		return relayLogPendingByteBudget + 1
	}
	return n
}

func relayLogTrimCacheLocked(keepSize int) {
	for relayLogCache.n > max(keepSize, 0) || relayLogCache.bytes > relayLogPendingByteBudget {
		relayLogCache.pop()
	}
}

// relayLogDropReason 记录一次淘汰是因为行数还是字节预算，只用于日志文案。
const (
	relayLogDropReasonRows  = "rows"
	relayLogDropReasonBytes = "bytes"
)
