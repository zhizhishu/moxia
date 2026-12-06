package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 断点摘要必须计入待落库字节估算（它跟着 RelayLog 在内存里活到落库那一刻），
// 但口径必须紧凑——BodyBytes 是出站字节数，不是这份摘要的长度。

func cacheSummaryFixture(slots int) *model.OutboundCacheSummary {
	summary := &model.OutboundCacheSummary{
		Status:    model.OutboundCacheSummaryStatusOK,
		Total:     slots,
		BodyBytes: 800 * 1024, // 出站 body 很大，但摘要不该按它计内存
	}
	for i := 0; i < slots; i++ {
		summary.Slots = append(summary.Slots, model.OutboundCacheSlot{
			Path:      "messages[12].content[1]",
			BlockType: "tool_result",
			CacheType: "ephemeral",
			TTL:       "1h",
		})
	}
	return summary
}

func TestRelayLogPendingEstimatorCountsCacheSummary(t *testing.T) {
	attempts := []model.ChannelAttempt{{ChannelID: 1, ChannelName: "ch", AttemptNum: 1, Status: model.AttemptSuccess}}
	base := relayLogPendingBytesOf(model.RelayLog{Attempts: attempts})

	summary := cacheSummaryFixture(3)
	withSummary := relayLogPendingBytesOf(model.RelayLog{
		Attempts: []model.ChannelAttempt{{
			ChannelID:    1,
			ChannelName:  "ch",
			AttemptNum:   1,
			Status:       model.AttemptSuccess,
			CacheSummary: summary,
		}},
	})

	delta := withSummary - base
	if delta < int64(len(summary.Status)) {
		t.Fatalf("cache summary must be counted, delta = %d", delta)
	}
	// 槽的四个短字符串都要算进去（紧凑口径：每个槽几十字节，不是 BodyBytes）。
	slotBytes := int64(0)
	for i := range summary.Slots {
		slotBytes += int64(len(summary.Slots[i].Path) + len(summary.Slots[i].BlockType) +
			len(summary.Slots[i].CacheType) + len(summary.Slots[i].TTL))
	}
	if delta < slotBytes {
		t.Fatalf("every slot string must be counted, delta = %d < slots = %d", delta, slotBytes)
	}
	if delta > 4096 {
		t.Fatalf("the estimate must stay compact, delta = %d", delta)
	}
	if got := relayLogPendingCacheSummaryBytes(nil); got != 0 {
		t.Fatalf("a nil summary must cost nothing, got %d", got)
	}
	// 槽越多越贵，且只涨这一点，不随 BodyBytes 变化。
	big := cacheSummaryFixture(8)
	big.BodyBytes = 40 << 20
	if a, b := relayLogPendingCacheSummaryBytes(summary), relayLogPendingCacheSummaryBytes(big); b <= a {
		t.Fatalf("more slots must estimate bigger: %d vs %d", a, b)
	}
	if relayLogPendingCacheSummaryBytes(big) > 2048 {
		t.Fatalf("8 slots must stay compact, got %d", relayLogPendingCacheSummaryBytes(big))
	}
}
