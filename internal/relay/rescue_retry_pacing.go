package relay

import (
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// 救援节奏已经收敛到 rescue_scheduler.go（名义退避 500ms 起、8s 封顶、有界非负抖动，
// 上游 Retry-After 一律取 max）。这里只剩「回退轮不许重打本次已试过的渠道」这一条
// 通道集合规则：它属于选路，不属于节奏。
//
// 历史包袱：本文件原来的 rescueRoundInterval / rescueRoundBackoff（固定 1s）和
// rescueBackoffWithRecoveryWait（拿本地错误覆盖 backoff）都是第二套节奏，已经删除——
// 同一份等待只允许有一个算法。

// excludeAttemptedChannels drops the channels this request already dispatched to. The
// access-route pool fallback is a SECOND pass over another candidate set, and it used to
// re-dispatch a channel that had just failed milliseconds earlier: with a single-candidate
// pool the upstream saw two requests 1ms apart for one retry (duplicate execution, and
// duplicate billing on a non-idempotent model call). The pass exists to reach channels the
// route did not try, so what has been attempted is removed from it.
func excludeAttemptedChannels(group dbmodel.Group, attempts []dbmodel.ChannelAttempt) (dbmodel.Group, bool) {
	if len(attempts) == 0 || len(group.Items) == 0 {
		return group, len(group.Items) > 0
	}
	burned := make(map[int]struct{}, len(attempts))
	for _, attempt := range attempts {
		if attempt.ChannelID != 0 {
			burned[attempt.ChannelID] = struct{}{}
		}
	}
	kept := make([]dbmodel.GroupItem, 0, len(group.Items))
	for _, item := range group.Items {
		if _, seen := burned[item.ChannelID]; seen {
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) == len(group.Items) {
		return group, true
	}
	group.Items = kept
	return group, len(kept) > 0
}
