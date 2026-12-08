package model

import (
	"fmt"
	"slices"
)

// ValidateChannelRaceSettings validates race parameters for a channel or request.
// Concurrency must be in [2, 5] (default 2 if 0/unspecified).
// Delay ms must be in [0, 5000] (default 0 if unspecified).
func ValidateChannelRaceSettings(raceMode bool, concurrency int, delayMs int) error {
	if !raceMode {
		return nil
	}
	if concurrency < 2 || concurrency > 5 {
		return fmt.Errorf("race_key_concurrency must be between 2 and 5 (got %d)", concurrency)
	}
	if delayMs < 0 || delayMs > 5000 {
		return fmt.Errorf("race_delay_ms must be between 0 and 5000 (got %d)", delayMs)
	}
	return nil
}

// ValidateChannelQueueSettings 校验排队旋钮（口径照 axonhub 的 biz.ValidateRateLimit）：
//   - 两个字段都必须 >= 0（负数不成意义，只能拒绝）；
//   - QueueSize > 0 必须有 MaxConcurrent > 0——没有并发上限就永远没有「满」，队列无从谈起，
//     静默接受只会让运营商以为「排队」生效了；QueueTimeoutMs 单独配（QueueSize=0）是允许的，
//     只是不生效（与 axonhub 一致）。
func ValidateChannelQueueSettings(maxConcurrent, queueSize, queueTimeoutMs int) error {
	if queueSize < 0 {
		return fmt.Errorf("queue_size must be >= 0 (got %d)", queueSize)
	}
	if queueTimeoutMs < 0 {
		return fmt.Errorf("queue_timeout_ms must be >= 0 (got %d)", queueTimeoutMs)
	}
	if queueSize > 0 && maxConcurrent <= 0 {
		return fmt.Errorf("queue_size requires max_concurrent > 0 (got queue_size=%d, max_concurrent=%d)", queueSize, maxConcurrent)
	}
	return nil
}

func (c *Channel) Validate() error {
	if c == nil {
		return nil
	}
	// Reject unknown detector letters instead of silently dropping them.
	// NormalizeRedactFlags keeps only the known alphabet, so "EX" would quietly
	// become "E" and the operator would believe a detector is on when it is not.
	// Failing the save is the only outcome they can notice.
	if HasInvalidRedactFlag(c.RedactFlags) {
		return fmt.Errorf("redact_flags 含有未知检测器字母 %q，可用字母为 %s", c.RedactFlags, RedactFlagLetters)
	}
	if c.RaceMode {
		concurrency := c.RaceKeyConcurrency
		if concurrency == 0 {
			concurrency = 2
		}
		if err := ValidateChannelRaceSettings(true, concurrency, c.RaceDelayMs); err != nil {
			return err
		}
	}
	// 排队旋钮是整条渠道上的一组值（创建时就能看全），所以直接按整条渠道校验。
	if err := ValidateChannelQueueSettings(c.MaxConcurrent, c.QueueSize, c.QueueTimeoutMs); err != nil {
		return err
	}
	// Probe overrides: 0 = follow global, so only negative values / absurd upper
	// bounds are rejected here; the effective cap itself is resolved at scheduling
	// time (channelDailyCapFor) and validated again upstream of the relay.
	if c.ProbeDailyCap < 0 || c.ProbeDailyCap > 100000 {
		return fmt.Errorf("probe_daily_cap must be an integer between 0 and 100000 (0 = follow global), got %d", c.ProbeDailyCap)
	}
	if c.ProbeMaxFailures < 0 || c.ProbeMaxFailures > 100 {
		return fmt.Errorf("probe_max_failures must be an integer between 0 and 100 (0 = follow global), got %d", c.ProbeMaxFailures)
	}
	return nil
}

func (req *ChannelUpdateRequest) Validate() error {
	if req == nil {
		return nil
	}
	// Same rule as Channel.Validate: only validate when the caller actually sets the
	// field, otherwise a PATCH that does not mention redaction would be rejected on
	// the stored value's behalf.
	if req.RedactFlags != nil && HasInvalidRedactFlag(*req.RedactFlags) {
		return fmt.Errorf("redact_flags 含有未知检测器字母 %q，可用字母为 %s", *req.RedactFlags, RedactFlagLetters)
	}
	// QueueSize/QueueTimeoutMs 的跨字段约束（QueueSize>0 需要 MaxConcurrent>0）不在这里判：
	// PATCH 只带其中一半字段，判定放在 op.ChannelUpdate 的合并校验里（那里能看到老行）。
	concurrency := 2
	if req.RaceKeyConcurrency != nil {
		concurrency = *req.RaceKeyConcurrency
	}
	delayMs := 0
	if req.RaceDelayMs != nil {
		delayMs = *req.RaceDelayMs
	}
	if req.RaceMode != nil && *req.RaceMode {
		if err := ValidateChannelRaceSettings(true, concurrency, delayMs); err != nil {
			return err
		}
	} else {
		if req.RaceKeyConcurrency != nil && (*req.RaceKeyConcurrency < 2 || *req.RaceKeyConcurrency > 5) {
			return fmt.Errorf("race_key_concurrency must be between 2 and 5 (got %d)", *req.RaceKeyConcurrency)
		}
		if req.RaceDelayMs != nil && (*req.RaceDelayMs < 0 || *req.RaceDelayMs > 5000) {
			return fmt.Errorf("race_delay_ms must be between 0 and 5000 (got %d)", *req.RaceDelayMs)
		}
	}
	// Probe override bounds mirror the scheduling semantics: 0 = follow global, and
	// only what the caller actually sent is validated (same reasoning as RedactFlags
	// above) — a PATCH that omits the field must not be rejected on the stored value's
	// behalf. ProbeModel carries no numeric bound; the empty string keeps the breaker
	// entry's own model.
	if req.ProbeDailyCap != nil && (*req.ProbeDailyCap < 0 || *req.ProbeDailyCap > 100000) {
		return fmt.Errorf("probe_daily_cap must be an integer between 0 and 100000 (0 = follow global), got %d", *req.ProbeDailyCap)
	}
	if req.ProbeMaxFailures != nil && (*req.ProbeMaxFailures < 0 || *req.ProbeMaxFailures > 100) {
		return fmt.Errorf("probe_max_failures must be an integer between 0 and 100 (0 = follow global), got %d", *req.ProbeMaxFailures)
	}
	return nil
}

// SupportsCapability 判断渠道能否承接某类非聊天流量。
//
// 🔴 空 Capabilities 必须退回按渠道类型判定 —— 这是上线零影响的安全带：
// 存量渠道没填过这个字段，行为必须与改动前完全一致。
// SupportsCapability: 渠道类型自带的能力 OR 能力位里勾选的（2026-10-31 决定）。
// 以前非空 Capabilities 会整体替换类型默认值——将来给嵌入渠道（type 5）加个别的能力位
// （例如 "rerank"）就会悄悄丢掉它本职的嵌入。现在类型默认值永远保留，勾选只做加法。
// 空 Capabilities 的存量渠道行为不变。
func (c *Channel) SupportsCapability(capability string) bool {
	if c == nil {
		return false
	}
	switch capability {
	case CapabilityEmbeddings:
		if c.Type == ChannelTypeOpenAIEmbedding {
			return true
		}
	}
	return slices.Contains(c.Capabilities, capability)
}
